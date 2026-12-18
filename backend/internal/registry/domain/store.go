package domain

import (
	"context"
	"errors"
	"time"

	"github.com/jfxdev/grom/backend/internal/foundation"
)

var ErrPolicyVersionChanged = errors.New("repository policies changed; reload before saving")

// ErrLifecycleRunActive reports that another lifecycle execution holds the
// repository's database lock.
var ErrLifecycleRunActive = errors.New("another lifecycle execution is already running")

type RetentionPolicyWriter interface {
	ReplaceRetentionPolicies(ctx context.Context, repositoryID foundation.ID, expectedVersion int, removed []foundation.ID, policies []Policy, schedule *RetentionSchedule, updatedAt time.Time) (int, error)
}

type Store interface {
	CreateRepository(ctx context.Context, repository *Repository) error
	EnsureRepository(ctx context.Context, repository *Repository) (*Repository, bool, error)
	ListRepositories(ctx context.Context, projectID foundation.ID) ([]Repository, error)
	ListRepositoriesPage(ctx context.Context, projectID foundation.ID, query string, request foundation.PageRequest) (foundation.PageResult[Repository], error)
	SearchRepositoriesAcrossProjects(ctx context.Context, query string, request foundation.PageRequest) (foundation.PageResult[RepositorySearchResult], error)
	SearchTagNamesPage(ctx context.Context, repositoryID foundation.ID, query string, sort TagSort, request foundation.PageRequest) (foundation.PageResult[string], error)
	FindRepository(ctx context.Context, projectID foundation.ID, name string) (*Repository, error)
	FindRepositoryByID(ctx context.Context, repositoryID foundation.ID) (*Repository, error)
	RepositoryExists(ctx context.Context, projectID foundation.ID, name string) (bool, error)
	ProjectHasRepositories(ctx context.Context, projectID foundation.ID) (bool, error)
	UpsertDiscoveredRepository(ctx context.Context, repository *Repository) error
	SetRepositoryStatus(ctx context.Context, repositoryID foundation.ID, status string) error
	RepositoryHasLiveManifests(ctx context.Context, repositoryID foundation.ID) (bool, error)
	ManifestObserved(ctx context.Context, repositoryID foundation.ID, tag, digest string) (bool, error)
	DeleteRepository(ctx context.Context, repositoryID foundation.ID) error
	SaveRepositoryProfile(ctx context.Context, repository *Repository) error
	ReplaceRepositoryPolicies(ctx context.Context, repositoryID foundation.ID, expectedVersion int, policies []Policy, schedule *RetentionSchedule, updatedAt time.Time) (int, error)
	ListScheduledRetentionRepositories(ctx context.Context) ([]Repository, error)
	UpsertManifestObservation(ctx context.Context, repositoryID foundation.ID, observation ManifestObservation, observedAt time.Time) error
	CompleteInventoryReconciliation(ctx context.Context, repositoryID foundation.ID, seenTags, seenDigests []string, observedAt time.Time) error
	ListManifestInventory(ctx context.Context, repositoryID foundation.ID) ([]ManifestInventory, error)
	ListManifestInventoryPage(ctx context.Context, repositoryID foundation.ID, query string, request foundation.PageRequest) (foundation.PageResult[ManifestInventory], error)
	ListManifestReferrersPage(ctx context.Context, repositoryID foundation.ID, subjectDigest string, request foundation.PageRequest) (foundation.PageResult[ManifestInventory], error)
	FindManifestInventory(ctx context.Context, repositoryID foundation.ID, digest string) (*ManifestInventory, error)
	MarkManifestDeleted(ctx context.Context, repositoryID foundation.ID, digest string, deletedAt time.Time) error
	CreateArtifactDeletion(ctx context.Context, deletion *ArtifactDeletion) error
	CompleteArtifactDeletion(ctx context.Context, deletionID foundation.ID, status, message string, completedAt time.Time) error
	ListArtifactDeletions(ctx context.Context, repositoryID foundation.ID) ([]ArtifactDeletion, error)
	ListArtifactDeletionsPage(ctx context.Context, repositoryID foundation.ID, request foundation.PageRequest) (foundation.PageResult[ArtifactDeletion], error)
	CreateLifecyclePreview(ctx context.Context, preview *LifecyclePreview) error
	FindLifecyclePreview(ctx context.Context, previewID foundation.ID) (*LifecyclePreview, error)
	SetLifecyclePreviewStatus(ctx context.Context, previewID foundation.ID, status string) error
	AcquireLifecycleLock(ctx context.Context, repositoryID, runID foundation.ID, now time.Time) error
	ReleaseLifecycleLock(ctx context.Context, repositoryID, runID foundation.ID) error
	LifecycleLockActive(ctx context.Context, staleBefore time.Time) (bool, error)
	LatestManifestDeletion(ctx context.Context) (*time.Time, error)
	CreateLifecycleRunFromPreview(ctx context.Context, run *LifecycleRun) error
	UpdateLifecycleRunItem(ctx context.Context, item *LifecycleRunItem) error
	CompleteLifecycleRun(ctx context.Context, runID foundation.ID, status string, completedAt time.Time) error
	ListLifecycleRuns(ctx context.Context, repositoryID foundation.ID) ([]LifecycleRun, error)
	ListLifecycleRunsPage(ctx context.Context, repositoryID foundation.ID, request foundation.PageRequest) (foundation.PageResult[LifecycleRun], error)
	FindLifecycleRun(ctx context.Context, runID foundation.ID) (*LifecycleRun, error)
}
