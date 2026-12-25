package guestproto

// The end of the processes before a stop.
//
// The daemon counts the work that is only on the sandbox disk when it stops
// a sandbox. While a process runs, it can write a file or make a commit after
// the count. So the daemon first ends the processes with OpQuiesce, then it
// counts, and then it stops the guest with OpShutdown.
//
// OpQuiesce ends the processes as OpShutdown does: SIGTERM, a wait of
// Request.TimeoutMS, then SIGKILL. The guest agent continues to run, but it
// starts only the execs of the daemon with an ID that starts with
// QuietExecPrefix. The guest stays so until it stops. Response.Running tells
// that a process still runs after the SIGKILL.

const (
	// OpQuiesce ends all processes, and keeps the guest agent. Feature:
	// FeatureQuiesce.
	OpQuiesce = "quiesce"
	// FeatureQuiesce is the feature of OpQuiesce.
	FeatureQuiesce = "quiesce"
	// QuietExecPrefix starts the ID of each exec that the guest agent starts
	// also after OpQuiesce: the scripts of the daemon for the clone.
	QuietExecPrefix = "sandpit-clone-"
)
