package features

// migrateAIConcurrencyV1 clamps every stored max_concurrent value to the new
// hard ceiling. Values below the ceiling (including 1) stay untouched so an
// operator can still choose to process fewer chats at a time.
func migrateAIConcurrencyV1(config map[string]any) (map[string]any, error) {
	value, ok := toInt(config["max_concurrent"])
	if !ok || value <= 0 {
		value = MaxAIConcurrency
	}
	if value > MaxAIConcurrency {
		value = MaxAIConcurrency
	}
	if value < 1 {
		value = 1
	}
	config["max_concurrent"] = value
	return config, nil
}

func init() {
	RegisterConfigMigrator("ai_concurrency", 1, migrateAIConcurrencyV1)
}
