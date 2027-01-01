package server

import "testing"

func TestParseMaintenanceEmailCommand(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		wantTo    string
		wantDry   bool
		wantError bool
	}{
		{name: "default recipient", args: []string{"--maintenance", "email", "test"}},
		{name: "explicit recipient", args: []string{"--maintenance", "email", "test", "--to", "ops@example.test"}, wantTo: "ops@example.test"},
		{name: "dry run", args: []string{"--maintenance", "email", "test", "--dry-run"}, wantDry: true},
		{name: "startup flag", args: []string{"--maintenance", "email", "test", "--config", "/srv/casai"}},
		{name: "missing recipient", args: []string{"--maintenance", "email", "test", "--to"}, wantError: true},
		{name: "extra positional", args: []string{"--maintenance", "email", "test", "unexpected"}, wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseMaintenanceEmailCommand(test.args)
			if (err != nil) != test.wantError || got.recipient != test.wantTo || got.dryRun != test.wantDry {
				t.Fatalf("parseMaintenanceEmailCommand() = (%#v, %v)", got, err)
			}
		})
	}
}

func TestMaskMaintenanceEmail(t *testing.T) {
	if got := maskMaintenanceEmail("operator@example.test"); got != "o***@example.test" {
		t.Fatalf("maskMaintenanceEmail() = %q", got)
	}
	if got := maskMaintenanceEmail("invalid"); got != "masked" {
		t.Fatalf("invalid recipient mask = %q", got)
	}
}
