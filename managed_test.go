package pgmo

import "testing"

func TestCapabilitiesManaged(t *testing.T) {
	cases := []struct {
		name  string
		caps  *Capabilities
		want  ManagedService
		admin bool
	}{
		{"nil", nil, ManagedNone, false},
		{"self-hosted", &Capabilities{Roles: map[string]RoleAccess{"app": {Privileges: true}}}, ManagedNone, false},
		{"rds admin", &Capabilities{Roles: map[string]RoleAccess{"rds_superuser": {Privileges: true}, "rdsadmin": {Superuser: true}}}, ManagedRDS, true},
		{"rds user", &Capabilities{Roles: map[string]RoleAccess{"rds_superuser": {}}}, ManagedRDS, false},
		{"azure admin", &Capabilities{Roles: map[string]RoleAccess{"azure_pg_admin": {Privileges: true}}}, ManagedAzure, true},
		{"cloud sql admin", &Capabilities{Roles: map[string]RoleAccess{"cloudsqlsuperuser": {Privileges: true}}}, ManagedCloudSQL, true},
		// A superuser holds every role's privileges: it needs no service's leave.
		{"superuser", &Capabilities{Superuser: true, Roles: map[string]RoleAccess{"rds_superuser": {Privileges: true}}}, ManagedRDS, false},
	}
	for _, c := range cases {
		if got := c.caps.Managed(); got != c.want {
			t.Errorf("%s: Managed() = %q, want %q", c.name, got, c.want)
		}
		if got := c.caps.ManagedAdmin(); got != c.admin {
			t.Errorf("%s: ManagedAdmin() = %v, want %v", c.name, got, c.admin)
		}
	}
}

func TestManagedServiceOwnsRole(t *testing.T) {
	cases := []struct {
		m    ManagedService
		role string
		want bool
	}{
		{ManagedRDS, "rdsadmin", true}, {ManagedAurora, "rds_superuser", true}, {ManagedRDS, "rdsreader", false},
		{ManagedAzure, "azuresu", true}, {ManagedAzure, "azure_app", false},
		{ManagedCloudSQL, "cloudsqlagent", true}, {ManagedCloudSQL, "postgres", false},
		{ManagedAlloyDB, "alloydbadmin", true}, {ManagedNone, "rdsadmin", false},
	}
	for _, c := range cases {
		if got := c.m.OwnsRole(c.role); got != c.want {
			t.Errorf("%q.OwnsRole(%q) = %v, want %v", c.m, c.role, got, c.want)
		}
	}
	for role, m := range managedRoles {
		if !m.OwnsRole(role) {
			t.Errorf("%s does not own its administrator role %s", m, role)
		}
	}
}
