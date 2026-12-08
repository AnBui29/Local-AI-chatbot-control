package features

import "fmt"

// ConfigMigrator upgrades one plugin config shape by one version.
type ConfigMigrator func(map[string]any) (map[string]any, error)

var configMigrators = map[string]map[int]ConfigMigrator{}

// RegisterConfigMigrator registers the step from->from+1 for one plugin code.
// Manifests stay at config_version 1 until a real shape change needs a step.
func RegisterConfigMigrator(code string, from int, migrator ConfigMigrator) {
	if configMigrators[code] == nil {
		configMigrators[code] = map[int]ConfigMigrator{}
	}
	configMigrators[code][from] = migrator
}

// MigrateConfig applies every registered step from the stored version to the
// manifest's current version. A missing step fails closed instead of silently
// serving a config the plugin no longer understands.
func MigrateConfig(manifest Manifest, from int, config map[string]any) (map[string]any, int, error) {
	if from <= 0 {
		from = manifest.ConfigVersion
	}
	if from > manifest.ConfigVersion {
		return nil, from, fmt.Errorf("%s config version %d is newer than manifest %d",
			manifest.Code, from, manifest.ConfigVersion)
	}
	current := make(map[string]any, len(config))
	for key, value := range config {
		current[key] = value
	}
	for version := from; version < manifest.ConfigVersion; version++ {
		migrator := configMigrators[manifest.Code][version]
		if migrator == nil {
			return nil, from, fmt.Errorf("%s has no config migrator %d->%d",
				manifest.Code, version, version+1)
		}
		next, err := migrator(current)
		if err != nil {
			return nil, from, fmt.Errorf("%s config %d->%d: %w",
				manifest.Code, version, version+1, err)
		}
		current = next
	}
	return current, manifest.ConfigVersion, nil
}
