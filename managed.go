package pgmo

// managed.go is what a managed PostgreSQL service leaves in the catalog, told
// from the roles alone: which service runs the server (Capabilities.Managed),
// whether the connected role is one of its administrators (ManagedAdmin), and
// which roles are the service's own (ManagedService.OwnsRole).

import (
	"slices"
	"strings"
)

// Managed is the managed service the server shows the marks of, from the roles
// read with the capabilities: a hint, as ServerInfo.Managed is. An Aurora
// server reads as ManagedRDS here, whose roles it has; ServerInfo tells them
// apart. ManagedNone when nothing was probed.
func (c *Capabilities) Managed() ManagedService {
	if c == nil {
		return ManagedNone
	}
	for _, name := range managedRoleNames() {
		if _, ok := c.Roles[name]; ok {
			return managedRoles[name]
		}
	}
	return ManagedNone
}

// ManagedAdmin reports whether the role is an administrator of a managed
// service: it holds the privileges of the role the service creates for them
// (rds_superuser, azure_pg_admin, cloudsqlsuperuser, alloydbsuperuser), without
// being a superuser. The service lets such a role do some of what PostgreSQL
// reserves for one — which, differs by service and release, and no catalog
// says.
func (c *Capabilities) ManagedAdmin() bool {
	if c == nil || c.Superuser {
		return false
	}
	for name := range managedRoles {
		if c.Roles[name].Privileges {
			return true
		}
	}
	return false
}

// managedOwnRoles are the roles each service creates for itself, by exact name
// and by prefix. Only a prefix the service keeps to itself is listed: a user
// may well have named a role rdsreader.
var managedOwnRoles = map[ManagedService]struct{ names, prefixes []string }{
	ManagedRDS: {names: []string{"rdsadmin", "rdsrepladmin", "rdstopmgr", "rds_ad", "rds_iam",
		"rds_password", "rds_replication", "rds_reserved", "rds_superuser"}},
	ManagedAzure:    {names: []string{"azuresu", "azure_pg_admin"}},
	ManagedCloudSQL: {prefixes: []string{"cloudsql"}},
	ManagedAlloyDB:  {prefixes: []string{"alloydb"}},
}

// OwnsRole reports whether name is a role the service creates for itself,
// which its users may at most be granted. False for ManagedNone.
func (m ManagedService) OwnsRole(name string) bool {
	if m == ManagedAurora {
		m = ManagedRDS
	}
	own := managedOwnRoles[m]
	return slices.Contains(own.names, name) ||
		slices.ContainsFunc(own.prefixes, func(p string) bool { return strings.HasPrefix(name, p) })
}
