package features

// migrateRetryFailedV1 keeps the old operator meaning: max_attempts was the
// number of retries, not total attempts. The alias is accepted for one release.
func migrateRetryFailedV1(config map[string]any) (map[string]any, error) {
	if old, ok := toInt(config["max_attempts"]); ok {
		config["max_retries"] = old
	}
	delete(config, "max_attempts")
	return config, nil
}

func init() {
	RegisterConfigMigrator("retry_failed", 1, migrateRetryFailedV1)
}

// normalizeRetryAlias accepts the old max_attempts key at the API boundary.
// Both keys with different values are a 400, never a silent winner.
func normalizeRetryAlias(manifest Manifest, config map[string]any) (map[string]any, bool) {
	if manifest.Code != "retry_failed" {
		return config, true
	}
	oldRaw, hasOld := config["max_attempts"]
	if !hasOld {
		return config, true
	}
	old, oldOK := toStrictInt(oldRaw)
	if !oldOK {
		// Leave the unknown key in place so ValidateConfig reports it.
		return config, true
	}
	if newRaw, hasNew := config["max_retries"]; hasNew {
		current, currentOK := toStrictInt(newRaw)
		if !currentOK || current != old {
			return config, false
		}
		copied := make(map[string]any, len(config))
		for key, value := range config {
			copied[key] = value
		}
		delete(copied, "max_attempts")
		return copied, true
	}
	copied := make(map[string]any, len(config)+1)
	for key, value := range config {
		copied[key] = value
	}
	copied["max_retries"] = old
	delete(copied, "max_attempts")
	return copied, true
}
