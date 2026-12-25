package api

// The names in SystemInfo.Features. A client looks for a name before it
// uses the function.
const (
	// FeatureOfficialTemplates tells that the daemon makes the official
	// agent templates: a create that needs one, or a pull of its name.
	FeatureOfficialTemplates = "official-templates"
	// FeatureAgentVersions tells that the daemon has the operations
	// listAgents and updateAgent.
	FeatureAgentVersions = "agent-versions"
	// FeatureBaseTemplates tells that the daemon knows the short names of
	// the base templates (slim, docker and full) in the place of a template
	// reference. For another daemon, "docker" is the image
	// docker.io/library/docker:latest.
	FeatureBaseTemplates = "base-templates"
)
