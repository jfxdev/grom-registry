package config

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
)

type DeploymentProfile string

const (
	DeploymentProfileDevelopment DeploymentProfile = "development"
	DeploymentProfilePermissive  DeploymentProfile = "permissive"
	DeploymentProfileStrict      DeploymentProfile = "strict"
)

type Config struct {
	HTTPAddress               string
	DatabaseURL               string
	RegistryURL               string
	PublicURL                 string
	DeploymentProfile         DeploymentProfile
	InsecureHTTP              bool
	DataDir                   string
	SigningKeyPath            string
	SigningCertPath           string
	SigningJWKSPath           string
	BootstrapEmail            string
	BootstrapUsername         string
	BootstrapPassword         string
	SessionTTL                time.Duration
	RegistryTokenTTL          time.Duration
	SecureCookies             bool
	EnableAPIDocs             bool
	MigrationLockWait         time.Duration
	TrustedProxies            []netip.Prefix
	AuthFailureLimit          int
	AuthFailureWindow         time.Duration
	AuthBlockDuration         time.Duration
	BackupAgentSocket         string
	RegistryMaintenanceSocket string
	SMTP                      SMTPConfig
	PullThroughCredentials    map[string]UpstreamCredential
	PullThroughMaxImports     int
	Automation                AutomationConfig
	Metrics                   MetricsConfig
	OIDC                      OIDCConfig
}

// OIDCConfig is empty when OpenID Connect sign-in is disabled. Like SMTP, the
// client secret is deployment configuration only: it is never persisted,
// logged, returned by the API, or included in backups.
type OIDCConfig struct {
	Enabled         bool
	Issuer          string
	ClientID        string
	ClientSecret    string
	DisplayName     string
	Scopes          []string
	GroupsClaim     string
	AutoCreateUsers bool
}

// MetricsConfig controls the optional Prometheus listener. It is disabled
// unless GROM_METRICS_ENABLED=true and always binds a dedicated address, never
// the public listener. The scrape token is validated while loading and only
// its SHA-256 digest is kept; AuthTokenDigest is nil when no token is set.
type MetricsConfig struct {
	Enabled         bool
	Address         string
	AuthTokenDigest []byte
	StorageInterval time.Duration
}

// AutomationConfig controls Grom's background maintenance. Both jobs are off
// unless explicitly enabled; repositories must additionally opt into
// scheduled retention through their policy set.
type AutomationConfig struct {
	RetentionEnabled bool
	GCEnabled        bool
	RetentionLimit   int
	WindowStart      string
	WindowDuration   time.Duration
	WindowTimezone   string
}

type UpstreamCredential struct {
	Username string
	Password string
}

type SMTPTLSMode string

const (
	SMTPTLSModeStartTLS SMTPTLSMode = "starttls"
	SMTPTLSModeTLS      SMTPTLSMode = "tls"
)

// SMTPConfig is empty when outbound email delivery is disabled. SMTP is kept
// separate from Identity state: credentials remain deployment configuration and
// are never persisted or exposed through the management API.
type SMTPConfig struct {
	Enabled     bool
	Host        string
	Port        int
	FromAddress string
	TLSMode     SMTPTLSMode
	Username    string
	Password    string
}

func Load() (Config, error) {
	dataDir := env("GROM_DATA_DIR", "./data")
	deploymentProfile, err := deploymentProfileEnv("GROM_DEPLOYMENT_PROFILE")
	if err != nil {
		return Config{}, err
	}
	secureCookies, err := strictBoolEnv("GROM_SECURE_COOKIES", false)
	if err != nil {
		return Config{}, err
	}
	allowInsecurePrivateHTTP, err := strictBoolEnv("GROM_ALLOW_INSECURE_PRIVATE_HTTP", false)
	if err != nil {
		return Config{}, err
	}
	enableAPIDocs, err := strictBoolEnv("GROM_ENABLE_API_DOCS", true)
	if err != nil {
		return Config{}, err
	}
	trustedProxies, err := trustedProxiesEnv("GROM_TRUSTED_PROXIES")
	if err != nil {
		return Config{}, err
	}
	if legacyTrust, legacyErr := strictBoolEnv("GROM_TRUST_PROXY_HEADERS", false); legacyErr != nil {
		return Config{}, legacyErr
	} else if legacyTrust {
		return Config{}, fmt.Errorf("GROM_TRUST_PROXY_HEADERS is unsafe and no longer supported; configure GROM_TRUSTED_PROXIES with explicit IP addresses or CIDR ranges")
	}
	authFailureLimit, err := positiveIntEnv("GROM_AUTH_FAILURE_LIMIT", 5)
	if err != nil {
		return Config{}, err
	}
	authFailureWindow, err := strictDurationEnv("GROM_AUTH_FAILURE_WINDOW", 5*time.Minute)
	if err != nil {
		return Config{}, err
	}
	authBlockDuration, err := strictDurationEnv("GROM_AUTH_BLOCK_DURATION", 15*time.Minute)
	if err != nil {
		return Config{}, err
	}
	smtp, err := smtpConfigFromEnv()
	if err != nil {
		return Config{}, err
	}
	pullThroughCredentials, err := pullThroughCredentialsFromEnv()
	if err != nil {
		return Config{}, err
	}
	pullThroughMaxImports, err := positiveIntEnv("GROM_PULL_THROUGH_MAX_CONCURRENT_IMPORTS", constants.DefaultPullThroughMaxConcurrentImports)
	if err != nil {
		return Config{}, err
	}
	automation, err := automationConfigFromEnv()
	if err != nil {
		return Config{}, err
	}
	httpAddress := env("GROM_HTTP_ADDRESS", ":8080")
	metrics, err := metricsConfigFromEnv(deploymentProfile, httpAddress)
	if err != nil {
		return Config{}, err
	}
	allowInsecureOIDCIssuer := deploymentProfile == DeploymentProfileDevelopment ||
		(deploymentProfile == DeploymentProfilePermissive && allowInsecurePrivateHTTP)
	oidc, err := oidcConfigFromEnv(allowInsecureOIDCIssuer)
	if err != nil {
		return Config{}, err
	}
	cfg := Config{
		HTTPAddress:               httpAddress,
		DatabaseURL:               env("GROM_DATABASE_URL", "sqlite://"+dataDir+"/grom.db"),
		RegistryURL:               env("GROM_REGISTRY_URL", "http://distribution:5000"),
		PublicURL:                 strings.TrimRight(env("GROM_PUBLIC_URL", "http://localhost:8080"), "/"),
		DeploymentProfile:         deploymentProfile,
		DataDir:                   dataDir,
		SigningKeyPath:            env("GROM_SIGNING_KEY_PATH", dataDir+"/signing-key.pem"),
		SigningCertPath:           env("GROM_SIGNING_CERT_PATH", dataDir+"/signing-cert.pem"),
		SigningJWKSPath:           env("GROM_SIGNING_JWKS_PATH", dataDir+"/jwks.json"),
		BootstrapEmail:            strings.ToLower(strings.TrimSpace(env("GROM_BOOTSTRAP_ADMIN_EMAIL", "admin@grom.local"))),
		BootstrapUsername:         strings.TrimSpace(env("GROM_BOOTSTRAP_ADMIN_USERNAME", "admin")),
		BootstrapPassword:         env("GROM_BOOTSTRAP_ADMIN_PASSWORD", ""),
		SessionTTL:                durationEnv("GROM_SESSION_TTL", constants.DefaultSessionHours*time.Hour),
		RegistryTokenTTL:          durationEnv("GROM_REGISTRY_TOKEN_TTL", constants.DefaultRegistryTokenTTL*time.Minute),
		SecureCookies:             secureCookies,
		EnableAPIDocs:             enableAPIDocs,
		MigrationLockWait:         durationEnv("GROM_MIGRATION_LOCK_TIMEOUT", 30*time.Second),
		TrustedProxies:            trustedProxies,
		AuthFailureLimit:          authFailureLimit,
		AuthFailureWindow:         authFailureWindow,
		AuthBlockDuration:         authBlockDuration,
		BackupAgentSocket:         env("GROM_BACKUP_AGENT_SOCKET", ""),
		RegistryMaintenanceSocket: env("GROM_REGISTRY_MAINTENANCE_SOCKET", ""),
		SMTP:                      smtp,
		PullThroughCredentials:    pullThroughCredentials,
		PullThroughMaxImports:     pullThroughMaxImports,
		Automation:                automation,
		Metrics:                   metrics,
		OIDC:                      oidc,
	}
	if cfg.BootstrapEmail == "" || cfg.BootstrapUsername == "" || cfg.BootstrapPassword == "" {
		return Config{}, fmt.Errorf("bootstrap administrator credentials cannot be empty")
	}
	insecureHTTP, err := validatePublicSecurity(
		cfg.PublicURL, cfg.SecureCookies, cfg.DeploymentProfile, allowInsecurePrivateHTTP,
	)
	if err != nil {
		return Config{}, err
	}
	cfg.InsecureHTTP = insecureHTTP
	return cfg, nil
}

func automationConfigFromEnv() (AutomationConfig, error) {
	retention, err := strictBoolEnv("GROM_SCHEDULED_RETENTION_ENABLED", false)
	if err != nil {
		return AutomationConfig{}, err
	}
	gc, err := strictBoolEnv("GROM_SCHEDULED_GC_ENABLED", false)
	if err != nil {
		return AutomationConfig{}, err
	}
	limit, err := positiveIntEnv("GROM_SCHEDULED_RETENTION_MAX_DELETIONS", constants.DefaultScheduledRetentionMaxDeletions)
	if err != nil {
		return AutomationConfig{}, err
	}
	if limit > constants.MaxRetentionScheduleDeletions {
		return AutomationConfig{}, fmt.Errorf("GROM_SCHEDULED_RETENTION_MAX_DELETIONS must be at most %d", constants.MaxRetentionScheduleDeletions)
	}
	duration, err := strictDurationEnv("GROM_MAINTENANCE_WINDOW_DURATION", 2*time.Hour)
	if err != nil {
		return AutomationConfig{}, err
	}
	return AutomationConfig{
		RetentionEnabled: retention, GCEnabled: gc, RetentionLimit: limit,
		WindowStart:    strings.TrimSpace(env("GROM_MAINTENANCE_WINDOW_START", "03:00")),
		WindowDuration: duration,
		WindowTimezone: strings.TrimSpace(env("GROM_MAINTENANCE_WINDOW_TIMEZONE", "UTC")),
	}, nil
}

func metricsConfigFromEnv(profile DeploymentProfile, httpAddress string) (MetricsConfig, error) {
	enabled, err := strictBoolEnv("GROM_METRICS_ENABLED", false)
	if err != nil {
		return MetricsConfig{}, err
	}
	address := strings.TrimSpace(os.Getenv("GROM_METRICS_ADDRESS"))
	token := os.Getenv("GROM_METRICS_AUTH_TOKEN")
	tokenFile := strings.TrimSpace(os.Getenv("GROM_METRICS_AUTH_TOKEN_FILE"))
	storageIntervalRaw := strings.TrimSpace(os.Getenv("GROM_METRICS_STORAGE_INTERVAL"))
	if !enabled {
		if address != "" || token != "" || tokenFile != "" || storageIntervalRaw != "" {
			return MetricsConfig{}, fmt.Errorf("GROM_METRICS_ENABLED=true is required when metrics settings are configured")
		}
		return MetricsConfig{}, nil
	}
	if address == "" {
		address = constants.DefaultMetricsAddress
	}
	metricsPort, err := listenPort(address)
	if err != nil {
		return MetricsConfig{}, fmt.Errorf("GROM_METRICS_ADDRESS must be host:port with a port between 1 and 65535")
	}
	if httpPort, httpErr := listenPort(httpAddress); httpErr == nil && httpPort == metricsPort {
		return MetricsConfig{}, fmt.Errorf("GROM_METRICS_ADDRESS must use a different port from GROM_HTTP_ADDRESS")
	}
	if token != "" && tokenFile != "" {
		return MetricsConfig{}, fmt.Errorf("configure only one of GROM_METRICS_AUTH_TOKEN and GROM_METRICS_AUTH_TOKEN_FILE")
	}
	if tokenFile != "" {
		token, err = readMetricsTokenFile(tokenFile)
		if err != nil {
			return MetricsConfig{}, err
		}
	}
	if token != "" {
		if err := validateMetricsToken(token); err != nil {
			return MetricsConfig{}, err
		}
	} else if profile == DeploymentProfileStrict {
		return MetricsConfig{}, fmt.Errorf("strict profile requires GROM_METRICS_AUTH_TOKEN or GROM_METRICS_AUTH_TOKEN_FILE when GROM_METRICS_ENABLED=true")
	}
	storageInterval := constants.DefaultMetricsStorageInterval
	if storageIntervalRaw != "" {
		storageInterval, err = time.ParseDuration(storageIntervalRaw)
		if err != nil || storageInterval < constants.MinMetricsStorageInterval {
			return MetricsConfig{}, fmt.Errorf("GROM_METRICS_STORAGE_INTERVAL must be a duration of at least %s", constants.MinMetricsStorageInterval)
		}
	}
	config := MetricsConfig{Enabled: true, Address: address, StorageInterval: storageInterval}
	if token != "" {
		digest := sha256.Sum256([]byte(token))
		config.AuthTokenDigest = digest[:]
	}
	return config, nil
}

func listenPort(address string) (int, error) {
	_, rawPort, err := net.SplitHostPort(address)
	if err != nil {
		return 0, err
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil || port < 1 || port > 65535 {
		return 0, fmt.Errorf("invalid port")
	}
	return port, nil
}

func readMetricsTokenFile(path string) (string, error) {
	return readSecretFile("GROM_METRICS_AUTH_TOKEN_FILE", path, constants.MaxMetricsAuthTokenLength)
}

// readSecretFile reads a Docker or Kubernetes secret file. Errors never
// include the file contents. One trailing line ending is removed because
// secret files are commonly written with a final newline.
func readSecretFile(name, path string, maxLength int) (string, error) {
	// Stat before opening: opening a FIFO would block startup until a writer
	// attached, without ever reaching the regular-file check.
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("%s could not be opened", name)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s must be a regular file", name)
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("%s could not be opened", name)
	}
	defer func() { _ = file.Close() }()
	// Re-check the opened file in case the path was replaced after Stat.
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() {
		return "", fmt.Errorf("%s must be a regular file", name)
	}
	content, err := io.ReadAll(io.LimitReader(file, int64(maxLength)+3))
	if err != nil {
		return "", fmt.Errorf("%s could not be read", name)
	}
	// One trailing line ending is allowed; anything longer is rejected rather
	// than truncated into a different credential.
	token := strings.TrimSuffix(strings.TrimSuffix(string(content), "\n"), "\r")
	if token == "" {
		return "", fmt.Errorf("%s must not be empty", name)
	}
	if len(token) > maxLength {
		return "", fmt.Errorf("%s must contain at most %d bytes", name, maxLength)
	}
	return token, nil
}

func validateMetricsToken(token string) error {
	if len(token) < constants.MinMetricsAuthTokenLength || len(token) > constants.MaxMetricsAuthTokenLength {
		return fmt.Errorf("the metrics auth token must be between %d and %d characters",
			constants.MinMetricsAuthTokenLength, constants.MaxMetricsAuthTokenLength)
	}
	for index := 0; index < len(token); index++ {
		if token[index] < 0x21 || token[index] > 0x7e {
			return fmt.Errorf("the metrics auth token must contain only visible ASCII characters")
		}
	}
	return nil
}

func pullThroughCredentialsFromEnv() (map[string]UpstreamCredential, error) {
	credentials := make(map[string]UpstreamCredential)
	for _, item := range []struct {
		upstream  string
		envPrefix string
	}{
		{upstream: constants.ProjectUpstreamDockerHub, envPrefix: "GROM_PULL_THROUGH_DOCKERHUB"},
		{upstream: constants.ProjectUpstreamGHCR, envPrefix: "GROM_PULL_THROUGH_GHCR"},
	} {
		username := strings.TrimSpace(os.Getenv(item.envPrefix + "_USERNAME"))
		password := os.Getenv(item.envPrefix + "_PASSWORD")
		if (username == "") != (password == "") {
			return nil, fmt.Errorf("%s_USERNAME and %s_PASSWORD must be configured together", item.envPrefix, item.envPrefix)
		}
		if username != "" {
			credentials[item.upstream] = UpstreamCredential{Username: username, Password: password}
		}
	}
	return credentials, nil
}

func smtpConfigFromEnv() (SMTPConfig, error) {
	host := strings.TrimSpace(os.Getenv("GROM_SMTP_HOST"))
	portRaw := strings.TrimSpace(os.Getenv("GROM_SMTP_PORT"))
	fromAddress := strings.TrimSpace(os.Getenv("GROM_SMTP_FROM_ADDRESS"))
	tlsModeRaw := strings.ToLower(strings.TrimSpace(os.Getenv("GROM_SMTP_TLS_MODE")))
	username := os.Getenv("GROM_SMTP_USERNAME")
	password := os.Getenv("GROM_SMTP_PASSWORD")

	if host == "" {
		if portRaw != "" || fromAddress != "" || tlsModeRaw != "" || username != "" || password != "" {
			return SMTPConfig{}, fmt.Errorf("GROM_SMTP_HOST is required when SMTP settings are configured")
		}
		return SMTPConfig{}, nil
	}
	if !validSMTPHost(host) {
		return SMTPConfig{}, fmt.Errorf("GROM_SMTP_HOST must be a hostname or IP address without a scheme or path")
	}
	port, err := strconv.Atoi(portRaw)
	if err != nil || port < 1 || port > 65535 {
		return SMTPConfig{}, fmt.Errorf("GROM_SMTP_PORT must be an integer between 1 and 65535")
	}
	parsedFrom, err := mail.ParseAddress(fromAddress)
	if err != nil || parsedFrom.Address != fromAddress {
		return SMTPConfig{}, fmt.Errorf("GROM_SMTP_FROM_ADDRESS must be a mailbox address without a display name")
	}
	tlsMode := SMTPTLSMode(tlsModeRaw)
	if tlsMode != SMTPTLSModeStartTLS && tlsMode != SMTPTLSModeTLS {
		return SMTPConfig{}, fmt.Errorf("GROM_SMTP_TLS_MODE must be starttls or tls")
	}
	if (username == "") != (password == "") {
		return SMTPConfig{}, fmt.Errorf("GROM_SMTP_USERNAME and GROM_SMTP_PASSWORD must be configured together")
	}
	return SMTPConfig{
		Enabled: true, Host: host, Port: port, FromAddress: parsedFrom.Address,
		TLSMode: tlsMode, Username: username, Password: password,
	}, nil
}

func validSMTPHost(host string) bool {
	if strings.Contains(host, "://") || strings.ContainsAny(host, "/@ \t\r\n") {
		return false
	}
	address := host
	if strings.HasPrefix(host, "[") || strings.HasSuffix(host, "]") {
		if !strings.HasPrefix(host, "[") || !strings.HasSuffix(host, "]") {
			return false
		}
		address = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	if net.ParseIP(address) != nil {
		return true
	}
	if address == "" || len(address) > 253 || strings.Contains(address, ":") {
		return false
	}
	for _, label := range strings.Split(address, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, character := range label {
			if (character < 'a' || character > 'z') && (character < 'A' || character > 'Z') &&
				(character < '0' || character > '9') && character != '-' {
				return false
			}
		}
	}
	return true
}

func env(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return fallback
}

func strictBoolEnv(key string, fallback bool) (bool, error) {
	raw, ok := os.LookupEnv(key)
	if !ok {
		return fallback, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s must be true or false", key)
	}
	return value, nil
}

func durationEnv(key string, fallback time.Duration) time.Duration {
	raw, ok := os.LookupEnv(key)
	if !ok {
		return fallback
	}
	value, err := time.ParseDuration(raw)
	if err != nil {
		return fallback
	}
	return value
}

func strictDurationEnv(key string, fallback time.Duration) (time.Duration, error) {
	raw, ok := os.LookupEnv(key)
	if !ok {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration", key)
	}
	return value, nil
}

func positiveIntEnv(key string, fallback int) (int, error) {
	raw, ok := os.LookupEnv(key)
	if !ok {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", key)
	}
	return value, nil
}

func deploymentProfileEnv(key string) (DeploymentProfile, error) {
	value := DeploymentProfile(strings.ToLower(strings.TrimSpace(env(key, string(DeploymentProfileStrict)))))
	switch value {
	case DeploymentProfileDevelopment, DeploymentProfilePermissive, DeploymentProfileStrict:
		return value, nil
	default:
		return "", fmt.Errorf("%s must be development, permissive, or strict", key)
	}
}

func trustedProxiesEnv(key string) ([]netip.Prefix, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return nil, nil
	}
	values := strings.Split(raw, ",")
	prefixes := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		candidate := strings.TrimSpace(value)
		prefix, err := netip.ParsePrefix(candidate)
		if err != nil {
			address, addressErr := netip.ParseAddr(candidate)
			if addressErr != nil {
				return nil, fmt.Errorf("%s contains invalid address or CIDR %q", key, candidate)
			}
			prefix = netip.PrefixFrom(address, address.BitLen())
		}
		prefixes = append(prefixes, prefix.Masked())
	}
	return prefixes, nil
}

func validatePublicSecurity(
	rawPublicURL string,
	secureCookies bool,
	profile DeploymentProfile,
	allowInsecurePrivateHTTP bool,
) (bool, error) {
	publicURL, err := url.Parse(rawPublicURL)
	if err != nil || publicURL.Scheme == "" || publicURL.Host == "" {
		return false, fmt.Errorf("GROM_PUBLIC_URL must be an absolute HTTP or HTTPS URL")
	}
	if publicURL.Scheme != "http" && publicURL.Scheme != "https" {
		return false, fmt.Errorf("GROM_PUBLIC_URL must use http or https")
	}
	if publicURL.User != nil || (publicURL.Path != "" && publicURL.Path != "/") ||
		publicURL.RawQuery != "" || publicURL.Fragment != "" {
		return false, fmt.Errorf("GROM_PUBLIC_URL must not contain credentials, a path, a query, or a fragment")
	}
	if allowInsecurePrivateHTTP && profile != DeploymentProfilePermissive {
		return false, fmt.Errorf("GROM_ALLOW_INSECURE_PRIVATE_HTTP is valid only when GROM_DEPLOYMENT_PROFILE=permissive")
	}

	if publicURL.Scheme == "https" {
		if !secureCookies {
			return false, fmt.Errorf("GROM_SECURE_COOKIES must be true when GROM_PUBLIC_URL uses https")
		}
		return false, nil
	}

	host := publicURL.Hostname()
	switch profile {
	case DeploymentProfileDevelopment:
		if !isLoopbackHost(host) {
			return false, fmt.Errorf("development GROM_PUBLIC_URL may use http only on a loopback address")
		}
		return false, nil
	case DeploymentProfilePermissive:
		if !allowInsecurePrivateHTTP {
			return false, fmt.Errorf("permissive HTTP requires GROM_ALLOW_INSECURE_PRIVATE_HTTP=true")
		}
		if !isPrivateHTTPHost(host) {
			return false, fmt.Errorf("permissive HTTP is allowed only for loopback, private, link-local, .home.arpa, or .local addresses")
		}
		return true, nil
	case DeploymentProfileStrict:
		return false, fmt.Errorf("strict GROM_PUBLIC_URL must use https")
	default:
		return false, fmt.Errorf("unsupported deployment profile %q", profile)
	}
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") {
		return true
	}
	address, err := netip.ParseAddr(host)
	return err == nil && address.IsLoopback()
}

func isPrivateHTTPHost(host string) bool {
	normalized := strings.ToLower(strings.TrimSuffix(host, "."))
	if isLoopbackHost(normalized) ||
		strings.HasSuffix(normalized, ".home.arpa") ||
		strings.HasSuffix(normalized, ".local") {
		return true
	}
	address, err := netip.ParseAddr(normalized)
	if err != nil {
		return false
	}
	return address.IsPrivate() || address.IsLinkLocalUnicast()
}

func oidcConfigFromEnv(allowInsecureIssuer bool) (OIDCConfig, error) {
	issuer := strings.TrimSpace(os.Getenv("GROM_OIDC_ISSUER_URL"))
	clientID := strings.TrimSpace(os.Getenv("GROM_OIDC_CLIENT_ID"))
	secret := os.Getenv("GROM_OIDC_CLIENT_SECRET")
	secretFile := strings.TrimSpace(os.Getenv("GROM_OIDC_CLIENT_SECRET_FILE"))
	displayName := strings.TrimSpace(os.Getenv("GROM_OIDC_DISPLAY_NAME"))
	scopesRaw := strings.TrimSpace(os.Getenv("GROM_OIDC_SCOPES"))
	groupsClaim := strings.TrimSpace(os.Getenv("GROM_OIDC_GROUPS_CLAIM"))
	autoCreateRaw := strings.TrimSpace(os.Getenv("GROM_OIDC_AUTO_CREATE_USERS"))
	if issuer == "" {
		if clientID != "" || secret != "" || secretFile != "" || displayName != "" || scopesRaw != "" ||
			groupsClaim != "" || autoCreateRaw != "" {
			return OIDCConfig{}, fmt.Errorf("GROM_OIDC_ISSUER_URL is required when OpenID Connect settings are configured")
		}
		return OIDCConfig{}, nil
	}
	parsed, err := url.Parse(issuer)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return OIDCConfig{}, fmt.Errorf("GROM_OIDC_ISSUER_URL must be an absolute URL without credentials, a query, or a fragment")
	}
	switch parsed.Scheme {
	case "https":
	case "http":
		if !allowInsecureIssuer {
			return OIDCConfig{}, fmt.Errorf("GROM_OIDC_ISSUER_URL must use https outside the development profile and opted-in permissive HTTP")
		}
	default:
		return OIDCConfig{}, fmt.Errorf("GROM_OIDC_ISSUER_URL must use http or https")
	}
	if clientID == "" {
		return OIDCConfig{}, fmt.Errorf("GROM_OIDC_CLIENT_ID is required when GROM_OIDC_ISSUER_URL is set")
	}
	if secret != "" && secretFile != "" {
		return OIDCConfig{}, fmt.Errorf("configure only one of GROM_OIDC_CLIENT_SECRET and GROM_OIDC_CLIENT_SECRET_FILE")
	}
	if secretFile != "" {
		secret, err = readSecretFile("GROM_OIDC_CLIENT_SECRET_FILE", secretFile, 4096)
		if err != nil {
			return OIDCConfig{}, err
		}
	}
	if displayName == "" {
		displayName = constants.OIDCDefaultName
	}
	if len([]rune(displayName)) > constants.MaxOIDCDisplayName || strings.ContainsFunc(displayName, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return OIDCConfig{}, fmt.Errorf("GROM_OIDC_DISPLAY_NAME must be at most %d printable characters", constants.MaxOIDCDisplayName)
	}
	if scopesRaw == "" {
		scopesRaw = constants.OIDCDefaultScopes
	}
	scopes := strings.Fields(scopesRaw)
	hasOpenID := false
	for _, scope := range scopes {
		if scope == "openid" {
			hasOpenID = true
		}
	}
	if !hasOpenID {
		return OIDCConfig{}, fmt.Errorf("GROM_OIDC_SCOPES must include openid")
	}
	if groupsClaim == "" {
		groupsClaim = constants.OIDCDefaultGroups
	}
	if strings.ContainsFunc(groupsClaim, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return OIDCConfig{}, fmt.Errorf("GROM_OIDC_GROUPS_CLAIM must be a single claim name")
	}
	autoCreate := false
	switch autoCreateRaw {
	case "", "false":
	case "true":
		autoCreate = true
	default:
		return OIDCConfig{}, fmt.Errorf("GROM_OIDC_AUTO_CREATE_USERS must be true or false")
	}
	return OIDCConfig{
		Enabled: true, Issuer: issuer, ClientID: clientID, ClientSecret: secret,
		DisplayName: displayName, Scopes: scopes, GroupsClaim: groupsClaim, AutoCreateUsers: autoCreate,
	}, nil
}
