package guestproto

import "time"

// The pause of the writes of a guest for a checkpoint.
//
// OpDiskFreeze stops all writes of the guest to the sandbox disk and writes
// the data that the guest still has in memory to the disk. The guest agent
// then answers with an OK Response frame, and the disk stays as it is until
// one of these events:
//
//   - The daemon sends one byte. The guest agent lets the guest write
//     again, and answers with a second Response frame. It is OK only when
//     the guest wrote nothing in the meantime.
//   - The stream ends, for example because the daemon stopped. The guest
//     agent lets the guest write again.
//   - Request.TimeoutMS passes, at most MaxFreeze. The guest agent lets the
//     guest write again, and the second Response frame is not OK.
//
// So no error of the daemon can leave a guest that cannot write. In a
// microVM, the guest agent freezes the ext4 file system of the read-write
// disk (FIFREEZE): the processes run on, and only a write waits. gVisor has
// no such call and keeps written data in its own memory, so the guest agent
// stops all processes with SIGSTOP and then calls sync. In the two cases,
// the memory of the processes is not part of the checkpoint.

const (
	// OpDiskFreeze stops the writes of the guest for a checkpoint. Feature:
	// FeatureDiskFreeze.
	OpDiskFreeze = "disk.freeze"
	// FeatureDiskFreeze is the feature of OpDiskFreeze.
	FeatureDiskFreeze = "disk-freeze"
	// MaxFreeze is the longest time for which a guest does not write.
	MaxFreeze = 10 * time.Minute
)
