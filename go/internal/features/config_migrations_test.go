package features

import "testing"

func TestMigrateConfigAppliesRegisteredSteps(t *testing.T) {
	code := "migration_test_plugin"
	RegisterConfigMigrator(code, 1, func(config map[string]any) (map[string]any, error) {
		config["added"] = true
		return config, nil
	})
	manifest := Manifest{Code: code, ConfigVersion: 2}
	config, version, err := MigrateConfig(manifest, 1, map[string]any{"old": "value"})
	if err != nil {
		t.Fatal(err)
	}
	if version != 2 || config["old"] != "value" || config["added"] != true {
		t.Fatalf("migrated = %#v version=%d", config, version)
	}
	if _, _, err := MigrateConfig(manifest, 3, nil); err == nil {
		t.Fatal("newer stored version was accepted")
	}
	if _, version, err := MigrateConfig(manifest, 0, map[string]any{}); err != nil || version != 2 {
		t.Fatalf("missing version = %d/%v", version, err)
	}
	missing := Manifest{Code: code + "_missing", ConfigVersion: 2}
	if _, _, err := MigrateConfig(missing, 1, nil); err == nil {
		t.Fatal("missing migrator did not fail closed")
	}
}

func TestRetryFailedV1MigratesMaxAttemptsToMaxRetries(t *testing.T) {
	manifest := Manifest{Code: "retry_failed", ConfigVersion: 2}
	config, version, err := MigrateConfig(manifest, 1, map[string]any{
		"max_attempts": 4, "delay_seconds": 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if version != 2 {
		t.Fatalf("version = %d", version)
	}
	if got, ok := config["max_retries"].(int); !ok || got != 4 {
		t.Fatalf("max_retries = %#v", config["max_retries"])
	}
	if _, exists := config["max_attempts"]; exists {
		t.Fatal("old alias survived migration")
	}
}

func TestValidateConfigAcceptsRetryAliasAndRejectsConflict(t *testing.T) {
	registry := &Registry{}
	manifest := Manifest{
		Code: "retry_failed",
		ConfigSchema: map[string]ConfigSpec{
			"max_retries":   {Type: "int"},
			"delay_seconds": {Type: "int"},
		},
	}
	clean, invalid := registry.ValidateConfig(manifest, map[string]any{"max_attempts": 4, "delay_seconds": 3})
	if len(invalid) != 0 {
		t.Fatalf("alias rejected: %v", invalid)
	}
	if got, ok := clean["max_retries"].(int); !ok || got != 4 {
		t.Fatalf("alias normalized to %#v", clean["max_retries"])
	}
	if _, exists := clean["max_attempts"]; exists {
		t.Fatal("alias was stored alongside max_retries")
	}
	_, invalid = registry.ValidateConfig(manifest, map[string]any{"max_attempts": 4, "max_retries": 2})
	if len(invalid) != 1 || invalid[0] != "max_retries" {
		t.Fatalf("conflict invalid = %v", invalid)
	}
}
