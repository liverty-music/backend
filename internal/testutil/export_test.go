package testutil

// TemplateNames returns, for each migration in dir up to and including
// version, the name of the template database that [NewDatabaseAt] copies.
func TemplateNames(dir, version string) ([]string, error) {
	history, err := migrationHistory(dir, version)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(history))
	for i, point := range history {
		names[i] = point.database
	}
	return names, nil
}
