package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"

	auditapp "github.com/jfxdev/grom/backend/internal/audit/application"
	auditstore "github.com/jfxdev/grom/backend/internal/audit/infrastructure/persistence/bun"
	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	"github.com/jfxdev/grom/backend/internal/httpapi"
	identityapp "github.com/jfxdev/grom/backend/internal/identity/application"
	identityoidc "github.com/jfxdev/grom/backend/internal/identity/infrastructure/oidc"
	identitystore "github.com/jfxdev/grom/backend/internal/identity/infrastructure/persistence/bun"
	identitysmtp "github.com/jfxdev/grom/backend/internal/identity/infrastructure/smtp"
	"github.com/jfxdev/grom/backend/internal/platform/automation"
	"github.com/jfxdev/grom/backend/internal/platform/backup"
	"github.com/jfxdev/grom/backend/internal/platform/config"
	"github.com/jfxdev/grom/backend/internal/platform/database"
	"github.com/jfxdev/grom/backend/internal/platform/diagnostics"
	"github.com/jfxdev/grom/backend/internal/platform/maintenance"
	"github.com/jfxdev/grom/backend/internal/platform/registrymaintenance"
	"github.com/jfxdev/grom/backend/internal/platform/telemetry"
	projectapp "github.com/jfxdev/grom/backend/internal/projects/application"
	projectstore "github.com/jfxdev/grom/backend/internal/projects/infrastructure/persistence/bun"
	registryapp "github.com/jfxdev/grom/backend/internal/registry/application"
	registrydomain "github.com/jfxdev/grom/backend/internal/registry/domain"
	"github.com/jfxdev/grom/backend/internal/registry/infrastructure/distribution"
	registrystore "github.com/jfxdev/grom/backend/internal/registry/infrastructure/persistence/bun"
	"github.com/jfxdev/grom/backend/internal/registry/infrastructure/signing"
	"github.com/jfxdev/grom/backend/internal/registry/infrastructure/upstream"
	"github.com/uptrace/bun"
)

var version = "dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := run(logger); err != nil {
		logger.Error("grom stopped", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.InsecureHTTP {
		logger.Warn(
			"grom is using explicitly permitted insecure private HTTP",
			"deployment_profile", cfg.DeploymentProfile,
			"public_url", cfg.PublicURL,
		)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	db, databaseKind, err := database.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer func() {
		if err := db.Close(); err != nil {
			logger.Error("close database", "error", err)
		}
	}()
	if err := database.MigrateWithDatabaseURL(ctx, db, databaseKind, cfg.DatabaseURL, cfg.MigrationLockWait, logger); err != nil {
		return err
	}
	var metrics *telemetry.Metrics
	if cfg.Metrics.Enabled {
		metrics = telemetry.New(version)
		migrationState := database.Inspect(ctx, db, databaseKind).Migration
		metrics.RegisterDatabase(db.DB, string(databaseKind), migrationState.AppliedVersion, migrationState.AppliedCount)
		if cfg.Metrics.AuthTokenDigest == nil {
			logger.Warn(
				"metrics endpoint has no bearer token; restrict network access to it or set GROM_METRICS_AUTH_TOKEN",
				"deployment_profile", cfg.DeploymentProfile, "metrics_address", cfg.Metrics.Address,
			)
		}
	}

	identityRepository := identitystore.New(db)
	projectRepository := projectstore.New(db)
	identityService := identityapp.New(identityRepository, cfg.SessionTTL)
	identityService.SetLifecycleKeyTransaction(func(ctx context.Context, write func(context.Context, identityapp.LifecycleKeyWriter, identityapp.LifecycleKeyAuditRecorder) error) error {
		return db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
			return write(ctx, identitystore.New(tx), auditapp.New(auditstore.New(tx)))
		})
	})
	var passwordResetMailer identityapp.PasswordResetMailer
	if cfg.SMTP.Enabled {
		passwordResetMailer, err = identitysmtp.New(identitysmtp.Config{
			Host: cfg.SMTP.Host, Port: cfg.SMTP.Port, FromAddress: cfg.SMTP.FromAddress,
			TLSMode:  identitysmtp.TLSMode(cfg.SMTP.TLSMode),
			Username: cfg.SMTP.Username, Password: cfg.SMTP.Password,
		})
		if err != nil {
			return fmt.Errorf("configure SMTP password reset delivery: %w", err)
		}
	}
	projectService := projectapp.New(projectRepository)
	registryRepository := registrystore.New(db)
	repositoryService := registryapp.NewRepositoryService(registryRepository)
	auditService := auditapp.New(auditstore.New(db))
	repositoryService.SetAuditRecorder(auditService)
	repositoryService.SetRetentionPolicyTransaction(func(ctx context.Context, write func(context.Context, registrydomain.RetentionPolicyWriter, registryapp.AuditRecorder) error) error {
		return db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
			return write(ctx, registrystore.New(tx), auditapp.New(auditstore.New(tx)))
		})
	})
	inventoryService := registryapp.NewInventoryService(registryRepository)
	maintenanceController := maintenance.New()
	var backupManager *backup.Manager
	if cfg.BackupAgentSocket != "" {
		backupManager = backup.NewManagerWithDatabase(
			backup.NewAgentClient(cfg.BackupAgentSocket),
			maintenanceController,
			func(checkpointContext context.Context) error {
				if err := database.Checkpoint(checkpointContext, db, databaseKind); err != nil {
					return err
				}
				if databaseKind == database.Postgres {
					return database.DumpPostgres(checkpointContext, cfg.DatabaseURL, "/database-backups/postgres.dump")
				}
				return nil
			},
			version, string(cfg.DeploymentProfile), string(databaseKind),
			func(completeContext context.Context, summary backup.Summary) error {
				return auditService.Record(
					completeContext,
					foundation.PrincipalRef{Kind: "system", ID: foundation.ID("grom")},
					constants.AuditBackupCreated,
					constants.AuditResourceBackup,
					foundation.ID(summary.BackupID),
					map[string]any{
						"gromVersion": summary.GromVersion,
						"totalBytes":  summary.TotalBytes,
					},
				)
			},
		)
	}

	restoreMarker, restoreMarkerPath, err := backup.ReadRestoreMarker(cfg.DataDir)
	if err != nil {
		return err
	}
	if restoreMarker.BackupID != "" {
		if err := identityService.InvalidateEphemeralCredentials(ctx); err != nil {
			return fmt.Errorf("invalidate restored ephemeral credentials: %w", err)
		}
		restoreID := foundation.ID(restoreMarker.BackupID)
		if err := auditService.RecordOnce(
			ctx,
			restoreID,
			foundation.PrincipalRef{Kind: "system", ID: foundation.ID("grom")},
			constants.AuditRestoreCompleted,
			constants.AuditResourceBackup,
			restoreID,
			map[string]any{"sourceVersion": restoreMarker.SourceVersion},
		); err != nil {
			return fmt.Errorf("record restore completion: %w", err)
		}
		if err := backup.ConsumeRestoreMarker(restoreMarkerPath); err != nil {
			return fmt.Errorf("consume restore marker: %w", err)
		}
		logger.Info("restored ephemeral credentials invalidated", "backup_id", restoreMarker.BackupID)
	}

	if err := identityService.BootstrapAdmin(
		ctx, cfg.BootstrapEmail, cfg.BootstrapUsername, cfg.BootstrapPassword,
	); err != nil {
		return err
	}

	signer, err := signing.LoadOrCreate(cfg.SigningKeyPath, cfg.SigningCertPath)
	if err != nil {
		return err
	}
	if err := signer.WriteJWKS(cfg.SigningJWKSPath); err != nil {
		return err
	}
	registryTokens := registryapp.NewTokenService(projectService, repositoryService, signer, cfg.RegistryTokenTTL)
	if metrics != nil {
		registryTokens.SetScopeDecisionObserver(metrics.TokenScopeAction)
	}
	distributionClient, err := distribution.NewClient(cfg.RegistryURL, registryTokens)
	if err != nil {
		return err
	}
	repositoryService.SetExistingRepositoryProbe(distributionClient.RepositoryExists)
	inventoryService.SetDistribution(distributionClient)
	inventoryService.SetProjectResolver(func(ctx context.Context, slug string) (foundation.ID, error) {
		project, err := projectService.Find(ctx, slug)
		if err != nil {
			return "", err
		}
		return project.ID, nil
	})
	lifecycleService := registryapp.NewLifecycleService(
		registryRepository, inventoryService, distributionClient, auditService, repositoryService,
	)
	artifactDeletionService := registryapp.NewArtifactDeletionService(
		registryRepository, repositoryService, inventoryService, distributionClient, auditService,
	)
	registryURL, err := url.Parse(cfg.RegistryURL)
	if err != nil {
		return err
	}
	upstreamCredentials := make(map[string]upstream.Credential, len(cfg.PullThroughCredentials))
	for name, credential := range cfg.PullThroughCredentials {
		upstreamCredentials[name] = upstream.Credential{Username: credential.Username, Password: credential.Password}
	}
	upstreamCopier, err := upstream.NewCopier(cfg.RegistryURL, upstreamCredentials)
	if err != nil {
		return err
	}
	pullThroughService := registryapp.NewPullThroughService(
		projectService, repositoryService, registryTokens, distributionClient, upstreamCopier,
		inventoryService.ObservePush, logger,
	)
	pullThroughService.SetMaxConcurrentImports(cfg.PullThroughMaxImports)
	if metrics != nil {
		lifecycleService.SetMetrics(metrics)
		artifactDeletionService.SetMetrics(metrics)
		pullThroughService.SetMetrics(metrics)
		metrics.RegisterPullThroughImports(pullThroughService.ImportsInFlight)
	}
	projectService.SetDeletionGuard(pullThroughService)
	var registryMaintenanceClient *registrymaintenance.Client
	if cfg.RegistryMaintenanceSocket != "" {
		registryMaintenanceClient = registrymaintenance.NewClient(cfg.RegistryMaintenanceSocket)
	}
	maintenanceWindow, err := automation.ParseWindow(cfg.Automation.WindowStart, cfg.Automation.WindowDuration, cfg.Automation.WindowTimezone)
	if err != nil {
		return err
	}
	if cfg.Automation.GCEnabled && registryMaintenanceClient == nil {
		return fmt.Errorf("GROM_SCHEDULED_GC_ENABLED requires GROM_REGISTRY_MAINTENANCE_SOCKET")
	}
	automationStore := automation.NewStore(db)
	if err := automationStore.InterruptRunning(ctx, time.Now().UTC()); err != nil {
		return fmt.Errorf("mark interrupted background maintenance: %w", err)
	}
	var garbageCollector *automation.GarbageCollector
	if registryMaintenanceClient != nil {
		garbageCollector = automation.NewGarbageCollector(automationStore, registryMaintenanceClient, maintenanceController, auditService)
		if metrics != nil {
			garbageCollector.SetMetrics(metrics)
		}
	}
	scheduler := automation.NewScheduler(automation.Options{
		Window: maintenanceWindow, RetentionEnabled: cfg.Automation.RetentionEnabled,
		GCEnabled: cfg.Automation.GCEnabled, RetentionLimit: cfg.Automation.RetentionLimit, Logger: logger,
	}, automationStore, &scheduledRetention{lifecycle: lifecycleService, projects: projectService}, garbageCollector, maintenanceController)
	diagnosticsOptions := diagnostics.Options{
		DatabaseKind: string(databaseKind),
		Deployment: diagnostics.Deployment{
			Profile: string(cfg.DeploymentProfile), InsecureHTTP: cfg.InsecureHTTP,
		},
		Database:     database.NewInspector(db, databaseKind),
		Distribution: distributionClient,
		Signing:      signer,
	}
	// Assign the optional probers only when configured: a nil pointer stored in
	// an interface is not a nil interface, and the diagnostics service would
	// call it instead of reporting the component as unavailable.
	if registryMaintenanceClient != nil {
		diagnosticsOptions.Storage = registryMaintenanceClient
	}
	if backupManager != nil {
		diagnosticsOptions.Backup = backupManager
	}
	diagnosticsService := diagnostics.New(diagnosticsOptions)
	var oidcService *identityapp.OIDCService
	if cfg.OIDC.Enabled {
		oidcProvider, err := identityoidc.New(identityoidc.Config{
			Issuer: cfg.OIDC.Issuer, ClientID: cfg.OIDC.ClientID, ClientSecret: cfg.OIDC.ClientSecret,
			RedirectURL: httpapi.OIDCRedirectURI(cfg.PublicURL), Scopes: cfg.OIDC.Scopes,
			GroupsClaim: cfg.OIDC.GroupsClaim,
		})
		if err != nil {
			return fmt.Errorf("configure OpenID Connect sign-in: %w", err)
		}
		oidcService = identityapp.NewOIDCService(identityService, identityRepository, oidcProvider, projectService, identityapp.OIDCOptions{
			DisplayName: cfg.OIDC.DisplayName, AutoCreateUsers: cfg.OIDC.AutoCreateUsers,
			GroupsClaim: cfg.OIDC.GroupsClaim, Scopes: cfg.OIDC.Scopes,
		})
		logger.Info("OpenID Connect sign-in is enabled", "issuer", cfg.OIDC.Issuer,
			"auto_create_users", cfg.OIDC.AutoCreateUsers, "public_client", cfg.OIDC.ClientSecret == "")
	}
	apiServer, err := httpapi.New(
		identityService, auditService, projectService, repositoryService, inventoryService,
		artifactDeletionService, lifecycleService,
		registryTokens, distributionClient,
		distribution.NewGateway(registryURL, registryTokens, distributionClient, pullThroughService, inventoryService.ObservePush, logger),
		logger, cfg.PublicURL, cfg.SecureCookies, cfg.EnableAPIDocs,
		string(cfg.DeploymentProfile), cfg.InsecureHTTP,
		httpapi.SecurityOptions{
			TrustedProxies: cfg.TrustedProxies, AuthFailureLimit: cfg.AuthFailureLimit,
			AuthFailureWindow: cfg.AuthFailureWindow, AuthBlockDuration: cfg.AuthBlockDuration,
		},
		httpapi.OperationalOptions{Backups: backupManager, Maintenance: maintenanceController, Database: string(databaseKind), RegistryMaintenance: registryMaintenanceClient, Diagnostics: diagnosticsService, PasswordResetMailer: passwordResetMailer, Version: version, Automation: scheduler, GarbageCollector: garbageCollector, Metrics: metrics, OIDC: oidcService},
	)
	if err != nil {
		return err
	}

	httpServer := &http.Server{
		Addr: cfg.HTTPAddress, Handler: apiServer.Handler(),
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second,
	}
	serverErrors := make(chan error, 2)
	var metricsServer *http.Server
	if metrics != nil {
		metricsServer = &http.Server{
			Addr: cfg.Metrics.Address, Handler: metrics.Handler(cfg.Metrics.AuthTokenDigest),
			ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
			WriteTimeout: 30 * time.Second, IdleTimeout: 90 * time.Second,
		}
		metricsListener, err := net.Listen("tcp", cfg.Metrics.Address)
		if err != nil {
			return fmt.Errorf("listen for metrics: %w", err)
		}
		go func() {
			logger.Info("metrics endpoint is listening", "address", cfg.Metrics.Address,
				"path", constants.MetricsPath, "authenticated", cfg.Metrics.AuthTokenDigest != nil)
			if err := metricsServer.Serve(metricsListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				serverErrors <- fmt.Errorf("metrics server: %w", err)
			}
		}()
	}
	go func() {
		logger.Info(
			"grom is ready",
			"address", cfg.HTTPAddress,
			"database", databaseKind,
			"deployment_profile", cfg.DeploymentProfile,
			"insecure_http", cfg.InsecureHTTP,
		)
		serverErrors <- httpServer.ListenAndServe()
	}()

	if metrics != nil {
		go metrics.RunStorageRefresh(ctx, telemetry.StorageSources{
			Physical:  physicalStorageSource(registryMaintenanceClient),
			Accounted: accountedStorageSource(projectService, inventoryService),
			Admit:     maintenanceController.Enter,
			Interval:  cfg.Metrics.StorageInterval,
			Logger:    logger,
		})
	}

	schedulerDone := make(chan struct{})
	go func() {
		defer close(schedulerDone)
		scheduler.Run(ctx)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if metricsServer != nil {
			_ = metricsServer.Shutdown(shutdownCtx)
		}
		err := httpServer.Shutdown(shutdownCtx)
		select {
		case <-schedulerDone:
		case <-shutdownCtx.Done():
			logger.Warn("background maintenance was still running at shutdown")
		}
		return err
	case err := <-serverErrors:
		if metricsServer != nil {
			_ = metricsServer.Close()
		}
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
