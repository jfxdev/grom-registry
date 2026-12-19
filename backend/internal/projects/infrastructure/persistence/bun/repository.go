package bunstore

import (
	"context"
	"time"

	"github.com/jfxdev/grom/backend/internal/constants"
	"github.com/jfxdev/grom/backend/internal/foundation"
	projectdomain "github.com/jfxdev/grom/backend/internal/projects/domain"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect"
)

type Repository struct {
	db *bun.DB
}

func New(db *bun.DB) *Repository {
	return &Repository{db: db}
}

func (r *Repository) CreateProject(ctx context.Context, project *projectdomain.Project, membership *projectdomain.Membership) error {
	return r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		p := fromProject(project)
		if _, err := tx.NewInsert().Model(p).Exec(ctx); err != nil {
			return err
		}
		_, err := tx.NewInsert().Model(fromMembership(membership)).Exec(ctx)
		return err
	})
}

func (r *Repository) DeleteProject(ctx context.Context, projectID foundation.ID) error {
	_, err := r.db.NewDelete().Model((*projectModel)(nil)).
		Where("id = ?", projectID.String()).Exec(ctx)
	return err
}

func (r *Repository) ListProjectsForPrincipal(ctx context.Context, principal foundation.PrincipalRef, systemAdmin bool) ([]projectdomain.Project, error) {
	var models []projectModel
	query := r.db.NewSelect().Model(&models)
	if !systemAdmin {
		query = query.Join("JOIN project_memberships AS m ON m.project_id = p.id").
			Where("m.principal_kind = ?", principal.Kind).
			Where("m.principal_id = ?", principal.ID.String())
	}
	if err := query.OrderExpr("p.created_at ASC").Scan(ctx); err != nil {
		return nil, err
	}
	result := make([]projectdomain.Project, 0, len(models))
	for i := range models {
		result = append(result, *toProject(&models[i]))
	}
	return result, nil
}

func (r *Repository) FindProjectBySlug(ctx context.Context, slug string) (*projectdomain.Project, error) {
	model := new(projectModel)
	if err := r.db.NewSelect().Model(model).Where("slug = ?", slug).Scan(ctx); err != nil {
		return nil, err
	}
	return toProject(model), nil
}

func (r *Repository) FindProjectByID(ctx context.Context, id foundation.ID) (*projectdomain.Project, error) {
	model := new(projectModel)
	if err := r.db.NewSelect().Model(model).Where("id = ?", id.String()).Scan(ctx); err != nil {
		return nil, err
	}
	return toProject(model), nil
}

func (r *Repository) ListMemberships(ctx context.Context, projectID foundation.ID) ([]projectdomain.Membership, error) {
	var models []membershipModel
	if err := r.db.NewSelect().Model(&models).Where("project_id = ?", projectID.String()).
		OrderExpr("created_at ASC").Scan(ctx); err != nil {
		return nil, err
	}
	result := make([]projectdomain.Membership, 0, len(models))
	for i := range models {
		result = append(result, *toMembership(&models[i]))
	}
	return result, nil
}

func (r *Repository) UpsertMembership(ctx context.Context, membership *projectdomain.Membership) error {
	model := fromMembership(membership)
	_, err := r.db.NewInsert().Model(model).
		On("CONFLICT (project_id, principal_kind, principal_id) DO UPDATE").
		Set("role = EXCLUDED.role").
		Set("source = EXCLUDED.source").Exec(ctx)
	return err
}

// groupMembershipSyncLockClass namespaces the per-principal advisory lock of
// group membership syncs ("GRMS").
const groupMembershipSyncLockClass int32 = 0x47524d53

func (r *Repository) SyncGroupMemberships(
	ctx context.Context,
	principal foundation.PrincipalRef,
	desired []foundation.ProjectRoleGrant,
) (foundation.MembershipSyncResult, error) {
	var result foundation.MembershipSyncResult
	err := r.db.RunInTx(ctx, nil, func(ctx context.Context, tx bun.Tx) error {
		result = foundation.MembershipSyncResult{}
		if r.db.Dialect().Name() == dialect.PG {
			// Serialize syncs of one principal before reading its memberships,
			// so two concurrent syncs cannot each miss the other's inserts. A
			// principal without memberships has no rows to lock. SQLite already
			// serializes write transactions.
			if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(?, hashtext(?))",
				groupMembershipSyncLockClass, principal.Kind+":"+principal.ID.String()); err != nil {
				return err
			}
		}
		var current []membershipModel
		if err := tx.NewSelect().Model(&current).
			Where("principal_kind = ?", principal.Kind).
			Where("principal_id = ?", principal.ID.String()).
			Scan(ctx); err != nil {
			return err
		}
		existing := make(map[string]membershipModel, len(current))
		for _, membership := range current {
			existing[membership.ProjectID] = membership
		}
		wanted := make(map[string]string, len(desired))
		for _, grant := range desired {
			wanted[grant.ProjectID.String()] = grant.Role
		}
		now := time.Now().UTC()
		for _, grant := range desired {
			projectID := grant.ProjectID.String()
			membership, found := existing[projectID]
			switch {
			case !found:
				exists, err := tx.NewSelect().Model((*projectModel)(nil)).Where("id = ?", projectID).Exists(ctx)
				if err != nil {
					return err
				}
				if !exists {
					continue
				}
				if _, err := tx.NewInsert().Model(&membershipModel{
					ProjectID: projectID, PrincipalKind: principal.Kind, PrincipalID: principal.ID.String(),
					Role: grant.Role, Source: constants.GrantSourceOIDCGroup, CreatedAt: now,
				}).Exec(ctx); err != nil {
					return err
				}
				result.Granted = append(result.Granted, grant)
			case membership.Source == constants.GrantSourceOIDCGroup && membership.Role != grant.Role:
				updated, err := tx.NewUpdate().Model((*membershipModel)(nil)).
					Set("role = ?", grant.Role).
					Where("project_id = ?", projectID).
					Where("principal_kind = ?", principal.Kind).
					Where("principal_id = ?", principal.ID.String()).
					Where("source = ?", constants.GrantSourceOIDCGroup).
					Exec(ctx)
				if err != nil {
					return err
				}
				// A grant an administrator made manual meanwhile is kept and
				// is not reported as changed.
				if affected, _ := updated.RowsAffected(); affected > 0 {
					result.Changed = append(result.Changed, grant)
				}
			}
		}
		for _, membership := range current {
			if membership.Source != constants.GrantSourceOIDCGroup {
				continue
			}
			if _, keep := wanted[membership.ProjectID]; keep {
				continue
			}
			deleted, err := tx.NewDelete().Model((*membershipModel)(nil)).
				Where("project_id = ?", membership.ProjectID).
				Where("principal_kind = ?", principal.Kind).
				Where("principal_id = ?", principal.ID.String()).
				Where("source = ?", constants.GrantSourceOIDCGroup).
				Exec(ctx)
			if err != nil {
				return err
			}
			if affected, _ := deleted.RowsAffected(); affected > 0 {
				result.Revoked = append(result.Revoked, foundation.ProjectRoleGrant{
					ProjectID: foundation.ID(membership.ProjectID), Role: membership.Role,
				})
			}
		}
		return nil
	})
	return result, err
}

func (r *Repository) DeleteMembership(ctx context.Context, projectID foundation.ID, principal foundation.PrincipalRef) error {
	_, err := r.db.NewDelete().Model((*membershipModel)(nil)).
		Where("project_id = ?", projectID.String()).
		Where("principal_kind = ?", principal.Kind).
		Where("principal_id = ?", principal.ID.String()).Exec(ctx)
	return err
}

func (r *Repository) FindMembership(ctx context.Context, projectID foundation.ID, principal foundation.PrincipalRef) (*projectdomain.Membership, error) {
	model := new(membershipModel)
	if err := r.db.NewSelect().Model(model).
		Where("project_id = ?", projectID.String()).
		Where("principal_kind = ?", principal.Kind).
		Where("principal_id = ?", principal.ID.String()).Scan(ctx); err != nil {
		return nil, err
	}
	return toMembership(model), nil
}

func fromProject(project *projectdomain.Project) *projectModel {
	return &projectModel{
		ID: project.ID.String(), Slug: project.Slug, Name: project.Name,
		Mode: project.Mode, Upstream: project.Upstream,
		CreatedBy: project.CreatedBy.String(), CreatedAt: project.CreatedAt,
	}
}

func toProject(model *projectModel) *projectdomain.Project {
	return &projectdomain.Project{
		ID: foundation.ID(model.ID), Slug: model.Slug, Name: model.Name,
		Mode: model.Mode, Upstream: model.Upstream,
		CreatedBy: foundation.ID(model.CreatedBy), CreatedAt: model.CreatedAt,
	}
}

func fromMembership(membership *projectdomain.Membership) *membershipModel {
	return &membershipModel{
		ProjectID: membership.ProjectID.String(), PrincipalKind: membership.PrincipalKind,
		PrincipalID: membership.PrincipalID.String(), Role: membership.Role,
		Source: membershipSource(membership.Source), CreatedAt: membership.CreatedAt,
	}
}

func membershipSource(source string) string {
	if source == "" {
		return constants.GrantSourceManual
	}
	return source
}

func toMembership(model *membershipModel) *projectdomain.Membership {
	return &projectdomain.Membership{
		ProjectID: foundation.ID(model.ProjectID), PrincipalKind: model.PrincipalKind,
		PrincipalID: foundation.ID(model.PrincipalID), Role: model.Role,
		Source: membershipSource(model.Source), CreatedAt: model.CreatedAt,
	}
}

var _ projectdomain.Repository = (*Repository)(nil)
