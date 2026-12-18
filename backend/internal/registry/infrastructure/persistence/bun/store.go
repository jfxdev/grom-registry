package bunstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	registrydomain "github.com/jfxdev/grom/backend/internal/registry/domain"
	"github.com/uptrace/bun"
)

type Store struct {
	db bun.IDB
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// likeContains builds a LIKE pattern that matches value as a literal
// substring, escaping %, _ and \ so callers can't inject wildcards.
// Pair with `LIKE ? ESCAPE '\'` in the query.
func likeContains(value string) string {
	return "%" + likeEscaper.Replace(value) + "%"
}

func New(db bun.IDB) *Store {
	return &Store{db: db}
}

func (s *Store) CreateRepository(ctx context.Context, repository *registrydomain.Repository) error {
	return s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		if _, err := tx.NewInsert().Model(fromRepository(repository)).Exec(ctx); err != nil {
			return err
		}
		for i := range repository.Policies {
			model, err := fromPolicy(&repository.Policies[i])
			if err != nil {
				return err
			}
			if _, err := tx.NewInsert().Model(model).Exec(ctx); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) EnsureRepository(
	ctx context.Context,
	repository *registrydomain.Repository,
) (*registrydomain.Repository, bool, error) {
	result, err := s.db.NewInsert().Model(fromRepository(repository)).
		On("CONFLICT (project_id, name) DO NOTHING").Exec(ctx)
	if err != nil {
		return nil, false, err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return nil, false, err
	}
	if rows == 1 {
		return repository, true, nil
	}
	existing, err := s.FindRepository(ctx, repository.ProjectID, repository.Name)
	return existing, false, err
}

func (s *Store) ListRepositories(ctx context.Context, projectID foundation.ID) ([]registrydomain.Repository, error) {
	var models []repositoryModel
	if err := s.db.NewSelect().Model(&models).
		Where("project_id = ?", projectID.String()).
		OrderExpr("name ASC").Scan(ctx); err != nil {
		return nil, err
	}
	result := make([]registrydomain.Repository, 0, len(models))
	withUsage := make([]*registrydomain.Repository, 0, len(models))
	for i := range models {
		repository := toRepository(&models[i])
		if err := s.loadRepositoryPolicies(ctx, repository); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return nil, err
		}
		withUsage = append(withUsage, repository)
		result = append(result, *repository)
	}
	s.attachStorageUsages(ctx, withUsage)
	for i := range result {
		result[i].AccountedUsage = withUsage[i].AccountedUsage
	}
	return result, nil
}

func (s *Store) ListRepositoriesPage(ctx context.Context, projectID foundation.ID, search string, request foundation.PageRequest) (foundation.PageResult[registrydomain.Repository], error) {
	name := ""
	if request.Cursor != "" {
		cursor, err := foundation.DecodePageCursor(request.Cursor, request.Scope)
		if err != nil {
			return foundation.PageResult[registrydomain.Repository]{}, err
		}
		name = cursor.Name
	}
	models := make([]repositoryModel, 0, request.Limit+1)
	query := s.db.NewSelect().Model(&models).Where("project_id = ?", projectID.String())
	if name != "" {
		query = query.Where("name > ?", name)
	}
	if value := strings.ToLower(strings.TrimSpace(search)); value != "" {
		like := likeContains(value)
		query = query.Where("(LOWER(name) LIKE ? ESCAPE '\\' OR LOWER(description) LIKE ? ESCAPE '\\')", like, like)
	}
	if err := query.OrderExpr("name ASC, id ASC").Limit(request.Limit + 1).Scan(ctx); err != nil {
		return foundation.PageResult[registrydomain.Repository]{}, err
	}
	result := foundation.PageResult[registrydomain.Repository]{Items: make([]registrydomain.Repository, 0, minRepositoryPage(len(models), request.Limit))}
	withUsage := make([]*registrydomain.Repository, 0, minRepositoryPage(len(models), request.Limit))
	for i := 0; i < minRepositoryPage(len(models), request.Limit); i++ {
		repository := toRepository(&models[i])
		if err := s.loadRepositoryPolicies(ctx, repository); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return foundation.PageResult[registrydomain.Repository]{}, err
		}
		withUsage = append(withUsage, repository)
		result.Items = append(result.Items, *repository)
	}
	s.attachStorageUsages(ctx, withUsage)
	for i := range result.Items {
		result.Items[i].AccountedUsage = withUsage[i].AccountedUsage
	}
	if len(models) > request.Limit {
		last := models[request.Limit-1]
		cursor, _ := foundation.EncodePageCursor(foundation.PageCursor{Scope: request.Scope, Name: last.Name})
		result.NextCursor = cursor
	}
	return result, nil
}

func minRepositoryPage(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (s *Store) FindRepository(ctx context.Context, projectID foundation.ID, name string) (*registrydomain.Repository, error) {
	model := new(repositoryModel)
	if err := s.db.NewSelect().Model(model).
		Where("project_id = ?", projectID.String()).
		Where("name = ?", name).Scan(ctx); err != nil {
		return nil, err
	}
	repository := toRepository(model)
	if err := s.loadRepositoryPolicies(ctx, repository); err != nil {
		return nil, err
	}
	s.attachStorageUsage(ctx, repository)
	return repository, nil
}

func (s *Store) FindRepositoryByID(ctx context.Context, repositoryID foundation.ID) (*registrydomain.Repository, error) {
	model := new(repositoryModel)
	if err := s.db.NewSelect().Model(model).Where("id = ?", repositoryID.String()).Scan(ctx); err != nil {
		return nil, err
	}
	repository := toRepository(model)
	if err := s.loadRepositoryPolicies(ctx, repository); err != nil {
		return nil, err
	}
	s.attachStorageUsage(ctx, repository)
	return repository, nil
}

func (s *Store) RepositoryExists(ctx context.Context, projectID foundation.ID, name string) (bool, error) {
	return s.db.NewSelect().Model((*repositoryModel)(nil)).
		Where("project_id = ?", projectID.String()).
		Where("name = ?", name).Exists(ctx)
}

func (s *Store) ProjectHasRepositories(ctx context.Context, projectID foundation.ID) (bool, error) {
	return s.db.NewSelect().Model((*repositoryModel)(nil)).
		Where("project_id = ?", projectID.String()).Exists(ctx)
}

func (s *Store) UpsertDiscoveredRepository(ctx context.Context, repository *registrydomain.Repository) error {
	model := fromRepository(repository)
	// Keep archived repositories archived while allowing a catalog observation to
	// activate known repositories. Performing the update separately avoids an
	// ambiguous target-column reference in PostgreSQL's ON CONFLICT clause.
	if _, err := s.db.NewUpdate().Model((*repositoryModel)(nil)).
		Set("status = ?", repository.Status).
		Set("updated_at = ?", repository.UpdatedAt).
		Where("project_id = ?", repository.ProjectID.String()).
		Where("name = ?", repository.Name).
		Where("status <> ?", constants.RepositoryStatusArchived).
		Exec(ctx); err != nil {
		return err
	}
	_, err := s.db.NewInsert().Model(model).On("CONFLICT (project_id, name) DO NOTHING").Exec(ctx)
	return err
}

func (s *Store) SetRepositoryStatus(ctx context.Context, repositoryID foundation.ID, status string) error {
	_, err := s.db.NewUpdate().Model((*repositoryModel)(nil)).
		Set("status = ?", status).
		Set("updated_at = ?", time.Now().UTC()).
		Where("id = ?", repositoryID.String()).Exec(ctx)
	return err
}

func (s *Store) RepositoryHasLiveManifests(ctx context.Context, repositoryID foundation.ID) (bool, error) {
	return s.db.NewSelect().Model((*manifestModel)(nil)).
		Where("repository_id = ?", repositoryID.String()).
		Where("state NOT IN (?, ?)", constants.InventoryStateDeleted, constants.InventoryStateMissing).
		Exists(ctx)
}

// ManifestObserved reports whether inventory records digest as live and, when
// tag is set, whether that attached tag currently points to it.
func (s *Store) ManifestObserved(ctx context.Context, repositoryID foundation.ID, tag, digest string) (bool, error) {
	if tag == "" {
		return s.db.NewSelect().Model((*manifestModel)(nil)).
			Where("repository_id = ?", repositoryID.String()).
			Where("digest = ?", digest).
			Where("state NOT IN (?, ?)", constants.InventoryStateDeleted, constants.InventoryStateMissing).
			Exists(ctx)
	}
	return s.db.NewSelect().TableExpr("registry_tags AS rt").
		Join("JOIN registry_manifests AS rm ON rm.id = rt.manifest_id").
		Where("rt.repository_id = ?", repositoryID.String()).
		Where("rt.name = ?", tag).
		Where("rt.detached_at IS NULL").
		Where("rm.digest = ?", digest).
		Where("rm.state NOT IN (?, ?)", constants.InventoryStateDeleted, constants.InventoryStateMissing).
		Exists(ctx)
}

func (s *Store) DeleteRepository(ctx context.Context, repositoryID foundation.ID) error {
	return s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		var projectID string
		if err := tx.NewSelect().Model((*repositoryModel)(nil)).Column("project_id").Where("id = ?", repositoryID.String()).Scan(ctx, &projectID); err != nil {
			return err
		}
		if _, err := tx.NewDelete().Model((*repositoryModel)(nil)).Where("id = ?", repositoryID.String()).Exec(ctx); err != nil {
			return err
		}
		return s.refreshProjectStorageSnapshot(ctx, tx, foundation.ID(projectID), time.Now().UTC())
	})
}

func (s *Store) SaveRepositoryProfile(ctx context.Context, repository *registrydomain.Repository) error {
	_, err := s.db.NewUpdate().Model((*repositoryModel)(nil)).
		Set("profile = ?", repository.Profile).
		Set("profile_source = ?", repository.ProfileSource).
		Set("profile_confidence = ?", repository.ProfileConfidence).
		Set("profile_inferred_at = ?", repository.ProfileInferredAt).
		Set("profile_needs_review = ?", repository.ProfileNeedsReview).
		Set("updated_at = ?", repository.UpdatedAt).
		Where("id = ?", repository.ID.String()).Exec(ctx)
	return err
}

func (s *Store) ReplaceRepositoryPolicies(
	ctx context.Context,
	repositoryID foundation.ID,
	expectedVersion int,
	policies []registrydomain.Policy,
	schedule *registrydomain.RetentionSchedule,
	updatedAt time.Time,
) (int, error) {
	return s.replacePolicies(ctx, repositoryID, expectedVersion, policies, schedule, updatedAt, nil)
}

func (s *Store) ReplaceRetentionPolicies(
	ctx context.Context,
	repositoryID foundation.ID,
	expectedVersion int,
	removed []foundation.ID,
	policies []registrydomain.Policy,
	schedule *registrydomain.RetentionSchedule,
	updatedAt time.Time,
) (int, error) {
	if removed == nil {
		removed = []foundation.ID{}
	}
	return s.replacePolicies(ctx, repositoryID, expectedVersion, policies, schedule, updatedAt, removed)
}

// A nil removed slice replaces the whole set. A non-nil slice names only the
// retention rows that the application has authorized this replacement to edit.
// A nil schedule keeps the stored retention schedule; either way the schedule
// shares the policy version.
func (s *Store) replacePolicies(
	ctx context.Context,
	repositoryID foundation.ID,
	expectedVersion int,
	policies []registrydomain.Policy,
	schedule *registrydomain.RetentionSchedule,
	updatedAt time.Time,
	removed []foundation.ID,
) (int, error) {
	nextVersion := expectedVersion + 1
	err := s.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		update := tx.NewUpdate().Model((*repositoryModel)(nil)).
			Set("policy_version = ?", nextVersion).
			Set("updated_at = ?", updatedAt)
		if schedule != nil {
			update = update.Set("retention_schedule_enabled = ?", schedule.Enabled).
				Set("retention_schedule_max_deletions = ?", schedule.MaxDeletionsPerRun)
		}
		result, err := update.
			Where("id = ?", repositoryID.String()).
			Where("policy_version = ?", expectedVersion).Exec(ctx)
		if err != nil {
			return err
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if rows != 1 {
			return registrydomain.ErrPolicyVersionChanged
		}
		if removed == nil || len(removed) != 0 {
			remove := tx.NewDelete().Model((*policyModel)(nil)).Where("repository_id = ?", repositoryID.String())
			if removed != nil {
				remove.Where("type = ? AND id IN (?)", constants.RepositoryPolicyRetention, bun.List(removed))
			}
			if _, err := remove.Exec(ctx); err != nil {
				return err
			}
		}
		for i := range policies {
			model, err := fromPolicy(&policies[i])
			if err != nil {
				return err
			}
			if _, err := tx.NewInsert().Model(model).Exec(ctx); err != nil {
				return err
			}
		}
		return nil
	})
	return nextVersion, err
}

func (s *Store) loadRepositoryPolicies(ctx context.Context, repository *registrydomain.Repository) error {
	var rows []struct {
		policyModel
		RepositoryPolicyVersion int  `bun:"repository_policy_version"`
		ScheduleEnabled         bool `bun:"repository_schedule_enabled"`
		ScheduleMaxDeletions    int  `bun:"repository_schedule_max_deletions"`
	}
	// Read the policy set, its retention schedule, and their version in the
	// same SELECT. The left join carries the current version even when the
	// last policy has been removed.
	if err := s.db.NewRaw(`
		SELECT rp.*, rr.policy_version AS repository_policy_version,
			rr.retention_schedule_enabled AS repository_schedule_enabled,
			rr.retention_schedule_max_deletions AS repository_schedule_max_deletions
		FROM registry_repositories AS rr
		LEFT JOIN repository_policies AS rp ON rp.repository_id = rr.id
		WHERE rr.id = ?
		ORDER BY rp.created_at ASC
	`, repository.ID).Scan(ctx, &rows); err != nil {
		return err
	}
	if len(rows) == 0 {
		return sql.ErrNoRows
	}
	policies := make([]registrydomain.Policy, 0, len(rows))
	for i := range rows {
		if rows[i].ID == "" {
			continue
		}
		policy, err := toPolicy(&rows[i].policyModel)
		if err != nil {
			return err
		}
		policies = append(policies, *policy)
	}
	repository.Policies = policies
	repository.PolicyVersion = rows[0].RepositoryPolicyVersion
	repository.RetentionSchedule = registrydomain.RetentionSchedule{
		Enabled: rows[0].ScheduleEnabled, MaxDeletionsPerRun: rows[0].ScheduleMaxDeletions,
	}
	return nil
}

// ListScheduledRetentionRepositories returns repositories that opted into
// scheduled retention, without policies or usage, in a stable order.
func (s *Store) ListScheduledRetentionRepositories(ctx context.Context) ([]registrydomain.Repository, error) {
	var models []repositoryModel
	if err := s.db.NewSelect().Model(&models).Where("retention_schedule_enabled = ?", true).
		OrderExpr("project_id ASC, name ASC").Scan(ctx); err != nil {
		return nil, err
	}
	repositories := make([]registrydomain.Repository, 0, len(models))
	for i := range models {
		repositories = append(repositories, *toRepository(&models[i]))
	}
	return repositories, nil
}

func fromRepository(repository *registrydomain.Repository) *repositoryModel {
	if repository.Profile == "" {
		repository.Profile = constants.RepositoryProfileUnknown
	}
	if repository.ProfileSource == "" {
		repository.ProfileSource = constants.ProfileSourceNone
	}
	if repository.ProfileConfidence == "" {
		repository.ProfileConfidence = constants.ClassificationConfidenceNone
	}
	if repository.CreationSource == "" {
		repository.CreationSource = constants.RepositoryCreationManual
	}
	if repository.RetentionSchedule.MaxDeletionsPerRun == 0 {
		repository.RetentionSchedule.MaxDeletionsPerRun = constants.DefaultRetentionScheduleMaxDeletions
	}
	return &repositoryModel{
		ID: repository.ID.String(), ProjectID: repository.ProjectID.String(), Name: repository.Name,
		Description: repository.Description, Status: repository.Status, CreationSource: repository.CreationSource,
		Profile: repository.Profile, ProfileSource: repository.ProfileSource,
		ProfileConfidence: repository.ProfileConfidence, ProfileInferredAt: repository.ProfileInferredAt,
		ProfileNeedsReview: repository.ProfileNeedsReview,
		PolicyVersion:      repository.PolicyVersion,
		ScheduleEnabled:    repository.RetentionSchedule.Enabled,
		ScheduleMaxDeletes: repository.RetentionSchedule.MaxDeletionsPerRun,
		CreatedAt:          repository.CreatedAt, UpdatedAt: repository.UpdatedAt,
	}
}

func toRepository(model *repositoryModel) *registrydomain.Repository {
	return &registrydomain.Repository{
		ID: foundation.ID(model.ID), ProjectID: foundation.ID(model.ProjectID), Name: model.Name,
		Description: model.Description, Status: model.Status, CreationSource: model.CreationSource,
		Profile: model.Profile, ProfileSource: model.ProfileSource,
		ProfileConfidence: model.ProfileConfidence, ProfileInferredAt: model.ProfileInferredAt,
		ProfileNeedsReview: model.ProfileNeedsReview, PolicyVersion: model.PolicyVersion,
		Policies: []registrydomain.Policy{},
		RetentionSchedule: registrydomain.RetentionSchedule{
			Enabled: model.ScheduleEnabled, MaxDeletionsPerRun: model.ScheduleMaxDeletes,
		},
		AccountedUsage: foundation.PendingStorageUsage(),
		CreatedAt:      model.CreatedAt, UpdatedAt: model.UpdatedAt,
	}
}

func fromPolicy(policy *registrydomain.Policy) (*policyModel, error) {
	configuration, err := json.Marshal(policy)
	if err != nil {
		return nil, err
	}
	return &policyModel{
		ID: policy.ID.String(), RepositoryID: policy.RepositoryID.String(), Type: policy.Type,
		ConfigurationJSON: string(configuration), Enabled: policy.Enabled, Version: policy.Version,
		CreatedAt: policy.CreatedAt, UpdatedAt: policy.UpdatedAt,
	}, nil
}

func toPolicy(model *policyModel) (*registrydomain.Policy, error) {
	var policy registrydomain.Policy
	if err := json.Unmarshal([]byte(model.ConfigurationJSON), &policy); err != nil {
		return nil, err
	}
	policy.ID = foundation.ID(model.ID)
	policy.RepositoryID = foundation.ID(model.RepositoryID)
	policy.Type = model.Type
	policy.Enabled = model.Enabled
	policy.Version = model.Version
	policy.CreatedAt = model.CreatedAt
	policy.UpdatedAt = model.UpdatedAt
	return &policy, nil
}

var _ registrydomain.Store = (*Store)(nil)
