package domain

import (
	"context"

	"github.com/jfxdev/grom/backend/internal/foundation"
)

type Repository interface {
	CreateProject(ctx context.Context, project *Project, membership *Membership) error
	DeleteProject(ctx context.Context, projectID foundation.ID) error
	ListProjectsForPrincipal(ctx context.Context, principal foundation.PrincipalRef, systemAdmin bool) ([]Project, error)
	FindProjectBySlug(ctx context.Context, slug string) (*Project, error)
	FindProjectByID(ctx context.Context, id foundation.ID) (*Project, error)
	ListMemberships(ctx context.Context, projectID foundation.ID) ([]Membership, error)
	UpsertMembership(ctx context.Context, membership *Membership) error
	DeleteMembership(ctx context.Context, projectID foundation.ID, principal foundation.PrincipalRef) error
	FindMembership(ctx context.Context, projectID foundation.ID, principal foundation.PrincipalRef) (*Membership, error)
	// SyncGroupMemberships makes the principal's group-granted memberships
	// equal desired in one transaction. Manual memberships are never changed,
	// and group-granted ones outside desired are removed.
	SyncGroupMemberships(ctx context.Context, principal foundation.PrincipalRef, desired []foundation.ProjectRoleGrant) (foundation.MembershipSyncResult, error)
}

type PagedRepository interface {
	ListProjectsPageForPrincipal(ctx context.Context, principal foundation.PrincipalRef, systemAdmin bool, request foundation.PageRequest) (foundation.PageResult[Project], error)
	ListMembershipsPage(ctx context.Context, projectID foundation.ID, filter MembershipFilter, request foundation.PageRequest) (MembershipPage, error)
}

// MembershipFilter keeps identity lookup outside the Projects context while
// allowing it to page only the membership records selected by a caller.
type MembershipFilter struct {
	// Kind restricts the listing to one principal kind; empty means every kind.
	Kind string
	// Principals restricts the listing to these principals. Nil means no
	// restriction, while an empty non-nil slice matches nothing.
	Principals []foundation.PrincipalRef
}

// MembershipPage is one page of memberships. Total counts every membership
// matching the filter, not only the ones on this page.
type MembershipPage struct {
	foundation.PageResult[Membership]
	Total int
}
