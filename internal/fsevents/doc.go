// Package fsevents watches host folders and gives their file events, for
// the replay in the guest.
//
// A guest program that watches a workspace file gets no event when a host
// program changes the file. This is true for the gVisor bind mounts and
// for virtio-fs. Thus the daemon watches the workspace on the host. It
// sends the events to the guest agent with guestproto.OpFSEvents, and the
// guest agent replays each event. The guest kernel then sends an event to
// the guest program.
//
// # Sources and watches
//
// A Source gives the events of the host. Make one Source for the daemon,
// and share it between all sandboxes. On Linux, New makes one inotify
// instance, because the host limit fs.inotify.max_user_instances is 128
// by default. On macOS, the Source makes one FSEvents stream for each
// Watch (see "macOS" below). The macOS Source needs cgo: a build with
// CGO_ENABLED=0 gets ErrUnsupported. On Windows, the Source opens one
// folder handle for each root (see "Windows" below). On other systems,
// New returns ErrUnsupported.
//
// Source.Watch starts a Watch for one sandbox. Options.Roots gives the
// host folders, usually the sources of the mounts. The index of a root is
// guestproto.FSEvent.Root. FSEvent.Path is relative to the root, with "/"
// between the names. The root itself has the path ".". Watch returns when
// all folders have a watch.
//
// # Links
//
// A guest can put a symbolic link in the workspace, and it can put a link
// in the place of a folder at any time. No link can move a watch out of
// the root:
//
//   - Watch opens each root with os.OpenRoot.
//   - A scan opens each subfolder in its open parent folder, with one
//     name and O_DIRECTORY|O_NOFOLLOW. The scan does not go into a link.
//   - For a folder that comes later, the Source opens the parent folder
//     through the os.Root of the root. The os.Root stops a path that goes
//     out of the root. The Source then compares the device and inode
//     numbers of the open folder with the numbers of the watch. When they
//     are not the same, a link took the place of a folder, and the Source
//     does not watch the new folder.
//   - The Source gives the kernel the path /proc/self/fd/N of the open
//     folder, with IN_ONLYDIR. The kernel goes to the open folder, and
//     does not look up a name again.
//
// Thus the names of host files outside the root never go to the guest.
// For the rules on macOS, see "macOS" below.
//
// # Folders that are not watched
//
//   - The folders in Root.Exclude, and the folders under them. Give the
//     shadow folders here, because the guest does not see the host folder
//     of a shadow folder. Also give the guest paths of other mounts under
//     the root.
//   - A folder "objects" under a ".git" folder, or in a root that is a
//     ".git" folder. Git writes many files there, and file watchers do
//     not need them.
//   - A folder whose name is not valid UTF-8, or whose path is longer than
//     guestproto.MaxFSPath.
//
// Do not give read-only mounts as roots. The guest cannot replay an event
// in a read-only folder.
//
// # Events
//
// The Source gives these events:
//
//	inotify event    FSEvent.Kind
//	IN_CREATE        FSCreate
//	IN_MOVED_TO      FSRename, for the new path
//	IN_MOVED_FROM    FSRemove, for the old path
//	IN_DELETE        FSRemove
//	IN_MODIFY        FSWrite
//	IN_ATTRIB        FSAttrib
//	IN_Q_OVERFLOW    FSOverflow, for all Watches
//
// FSEvent.Dir tells that the path is a folder. When a folder comes later,
// the Source watches it and its subfolders. It also gives an FSCreate
// event for each entry in them, because a program can make the entries
// before the watch is in place.
//
// IN_Q_OVERFLOW tells that the kernel lost events. The Source then scans
// the roots of each Watch again. A folder that came in the lost events
// gets a watch, and a folder that went away loses its watch. A rescan
// starts at least 1 s after the end of the last rescan. A rescan that
// waits gives one more FSOverflow event.
//
// A name that is not valid UTF-8 cannot go in an FSEvent. For such a name,
// and for a path longer than guestproto.MaxFSPath, the Source gives an
// FSWrite event for the parent folder, with Dir set.
//
// # Coalescing
//
// Next waits Window (50 ms) after the first event, and then returns the
// waiting events as one batch. In a burst, for example of an install of
// packages, it waits up to MaxWindow (1 s), or until 1024 events wait. A path
// has one event in a batch. When a path gets more events, the last FSRemove
// wins. Otherwise the order is FSCreate, FSRename, FSWrite, FSAttrib. A batch
// has at most MaxBatch (256) events, and its JSON frame is smaller than
// guestproto.MaxFrame. The next calls return the other events at once.
//
// At most MaxPending (4096) paths wait. One more path replaces all
// waiting events with one FSOverflow event with no path. The Watch then
// drops events until Next returns the FSOverflow event. Thus a guest that
// makes many files cannot fill the memory of the daemon.
//
// # Echoes
//
// The guest replays an event with a change of the file mode to the same
// mode. The host then sees an IN_ATTRIB event, which would come back to
// the guest again. Call Watch.Replayed before you send a batch to the
// guest, and Watch.Acked when the guest replayed it. For EchoWindow (2 s)
// after each call, the Watch then drops a host IN_ATTRIB event on each path of
// the batch and on its parent folder. For an FSOverflow event, it drops the
// IN_ATTRIB event of each root. The guest agent also finds the echoes that come
// later, and the changes that the guest made itself
// (internal/guest/agent/fsseen.go).
//
// # Watch cap
//
// Options.MaxWatches is the largest number of folders of one Watch. The
// daemon gives the file_events.max_watches setting. The Source also uses
// a quarter of /proc/sys/fs/inotify/max_user_watches when that is lower.
// When a folder is over the cap, or the kernel has no more watches
// (ENOSPC), the folder gets no watch. Watch.Limited then tells true, and
// Options.OnLimit is called one time. The daemon then adds "file-events"
// to the limited features of the sandbox. Limited stays true until Close.
// On macOS, the cap does not apply.
//
// # macOS
//
// The FSEvents stream of a Watch watches each root and all folders under
// it, so the Source keeps no watch for each folder. Watches gives the
// number of roots, and Limited stays false. The stream gives the absolute
// path and the flags of each changed item:
//
//   - The Source uses an event only when its path is in the folder of a
//     root. The prefixes of a root are the path of the open root from the
//     kernel (F_GETPATH), its path with no links, and its path in Options.
//     A prefix must name the same folder as the open root.
//   - The rules of the Linux Source for excluded folders, ".git/objects",
//     names that are not valid UTF-8 and long paths also apply.
//   - The system merges the flags of a path, so the flags can also tell
//     older changes. Thus the Source looks at the path through the
//     os.Root of the root. A path that is gone gives FSRemove. For a path
//     that is there, the flags give the kind: created, removed or cloned
//     gives FSCreate, renamed gives FSRename, modified gives FSWrite, and
//     a change of the metadata gives FSAttrib.
//   - For a folder that comes later or moves into the root, the Source
//     gives an FSCreate event for each entry in it and in its subfolders.
//     It does not go into a link. It stops after MaxPending entries.
//   - An event that tells lost events (MustScanSubDirs, UserDropped,
//     KernelDropped), a changed root (RootChanged), or a mount or unmount
//     in a root gives FSOverflow.
//
// The echo of a replay can also have the older flags of the path. Thus
// an event with a change of the metadata on a path in EchoWindow after
// Replayed is an echo when the modification time of the path is not after
// the time of Replayed. The Source then drops the event. On a file system
// with a resolution of one second (HFS+), a write in the same second as
// the replay can look like an echo.
//
// # Windows
//
// The Source opens a folder handle for each root, and reads its changes
// with ReadDirectoryChangesW. One call reports the changes of the root and
// of all folders under it, so the Source keeps no watch for each folder.
// Watches gives the number of roots, and Limited stays false. The handle
// lets other programs remove and rename the root. But while the Watch is
// open, Windows does not let a program rename a folder above the root.
//
//   - The handle must name the folder of the open os.Root of the root.
//     When a link took the place of the folder between the two opens,
//     Watch fails.
//   - Each change record gives an action and the path relative to the
//     root. parseNotify checks the size of each record. The Source maps
//     the actions as the macOS Source maps the flags, and it looks at the
//     path through the os.Root: added gives FSCreate, a new name gives
//     FSRename, modified gives FSWrite, and a path that is gone gives
//     FSRemove.
//   - A record has no flag that tells a change of the data from a change
//     of the metadata. Thus a modified record in EchoWindow after
//     Replayed is an echo when the write time of the path is not after
//     the time of Replayed.
//   - A name with a stream ("file.txt:Zone.Identifier") gives a change of
//     the file, because the guest sees no streams.
//   - A name that is not valid UTF-16 gives an FSWrite event for the
//     parent folder.
//   - For a folder that comes later or moves into the root, the Source
//     gives an FSCreate event for each entry in it, as on macOS. It does
//     not go into a link or a junction.
//   - A full buffer (64 KiB) means that Windows lost changes. It gives
//     FSOverflow, and the guest replays each root. A handle that fails,
//     for example because the root is gone, also gives FSOverflow. The
//     root then has no events.
package fsevents
