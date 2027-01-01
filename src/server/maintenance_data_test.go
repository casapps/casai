package server

import "testing"

func TestParseMaintenanceDataCommand(t *testing.T) {
	tests := []struct {
		args    []string
		action  string
		wantErr bool
	}{
		{args: []string{"--maintenance", "data", "export", "--user", "alice", "--output", "-"}, action: "data export"},
		{args: []string{"--maintenance", "data", "delete", "--owner", "owner-a", "--yes"}, action: "data delete"},
		{args: []string{"--maintenance", "compliance", "report"}, action: "compliance report"},
		{args: []string{"--maintenance", "data", "delete", "--user", "alice", "--owner", "owner-a"}, wantErr: true},
		{args: []string{"--maintenance", "data", "export", "--owner", "owner-a", "--yes"}, wantErr: true},
		{args: []string{"--maintenance", "data", "unknown", "--user", "alice"}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.args[2], func(t *testing.T) {
			command, err := parseMaintenanceDataCommand(test.args)
			if (err != nil) != test.wantErr {
				t.Fatalf("parse error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && command.action != test.action {
				t.Fatalf("action = %q, want %q", command.action, test.action)
			}
		})
	}
}

func TestEnabledComplianceStandardsUsesCanonicalList(t *testing.T) {
	values := map[string]any{"compliance": map[string]any{"standards": []any{"gdpr", "pdpa_th"}}}
	got := enabledComplianceStandards(values)
	if len(got) != 2 || got[0] != "gdpr" || got[1] != "pdpa_th" {
		t.Fatalf("enabledComplianceStandards() = %v, want [gdpr pdpa_th]", got)
	}
	if got := enabledComplianceStandards(map[string]any{"compliance": map[string]any{"gdpr": true}}); len(got) != 0 {
		t.Fatalf("legacy compliance booleans returned %v", got)
	}
}
