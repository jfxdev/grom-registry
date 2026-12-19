package foundation

// ProjectRoleGrant is a project role derived from an external source, such as
// an OpenID Connect group mapping. Identity computes grants; Projects applies
// them without either context reading the other's tables.
type ProjectRoleGrant struct {
	ProjectID ID
	Role      string
}

// MembershipSyncResult reports the memberships a group sync created, changed,
// or revoked, so the caller can audit each change exactly once.
type MembershipSyncResult struct {
	Granted []ProjectRoleGrant
	Changed []ProjectRoleGrant
	Revoked []ProjectRoleGrant
}
