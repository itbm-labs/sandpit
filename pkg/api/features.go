package api

// The names in SystemInfo.Features. A client looks for a name before it
// uses the function.
const (
	// FeatureAgentRun tells that the daemon starts an agent with the
	// arguments, the prompt or the conversation of one run: the fields
	// agent_args, resume, prompt and headless of ExecCreate, and
	// start_agent of a create and a start.
	FeatureAgentRun = "agent-run"
	// FeatureSensitiveFolders tells that the daemon refuses a create with
	// the home folder or a folder with keys, and that a create has
	// allow_sensitive_folders.
	FeatureSensitiveFolders = "sensitive-folders"
	// FeatureAgentConfig tells that the daemon can share the configuration
	// files of the user for an agent (agent_config).
	FeatureAgentConfig = "agent-config"
)
