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
	// FeatureAgentRun tells that the daemon starts an agent with the
	// arguments, the prompt or the conversation of one run: the fields
	// agent_args, resume, prompt and headless of ExecCreate, and
	// start_agent of a create and a start.
	FeatureAgentRun = "agent-run"
	// FeatureSensitiveFolders tells that the daemon refuses a create and a
	// new mount of an update with the home folder or a folder with keys, and
	// that both have allow_sensitive_folders.
	FeatureSensitiveFolders = "sensitive-folders"
	// FeatureAgentConfig tells that the daemon can share the configuration
	// files of the user for an agent (agent_config).
	FeatureAgentConfig = "agent-config"
	// FeatureUpdateLabels tells that an update can change the labels of a
	// sandbox (labels and remove_labels).
	FeatureUpdateLabels = "update-labels"
	// FeatureBaseImage tells that a create can give an image that gets the
	// files of the agent (base_image).
	FeatureBaseImage = "base-image"
	// FeaturePersonal tells that a create can turn the personal setup of the
	// settings off.
	FeaturePersonal = "personal"
	// FeaturePackageCaches tells that a create can give a sandbox shared
	// package caches (caches and cache_scope).
	FeaturePackageCaches = "package-caches"
)
