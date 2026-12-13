package a13n

// NewFreshRunEnvironment selects a fresh environment from a template.
// Use RunEnvironment.FromFreshRunEnvironment for additional settings.
func NewFreshRunEnvironment(templateID string) (RunEnvironment, error) {
	var environment RunEnvironment
	err := environment.FromFreshRunEnvironment(FreshRunEnvironment{TemplateID: templateID})
	return environment, err
}

// NewExistingRunEnvironment selects an existing environment by ID.
// Use RunEnvironment.FromExistingRunEnvironment for additional settings.
func NewExistingRunEnvironment(environmentID string) (RunEnvironment, error) {
	var environment RunEnvironment
	err := environment.FromExistingRunEnvironment(ExistingRunEnvironment{EnvironmentID: environmentID})
	return environment, err
}

// NewNoPrimaryEnvironment explicitly runs without a primary environment.
// Omit RunOptions.Environment to keep the configured default instead.
func NewNoPrimaryEnvironment() (RunEnvironment, error) {
	var environment RunEnvironment
	err := environment.FromNoPrimaryEnvironment(NoPrimaryEnvironment{})
	return environment, err
}
