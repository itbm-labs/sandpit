// Package winjail starts the helper of a sandbox on Windows (sandpit-vmm,
// which starts openvmm.exe) in a jail: a restricted access token and a job
// object. Linux uses namespaces, seccomp and Landlock for the same purpose,
// and macOS uses a Seatbelt profile.
//
// Start makes the jail and starts the program in it. IsHelper finds a
// helper again after a daemon restart, and Terminate stops it. TakeJob is
// for the helper: it keeps the job handle that the daemon passed to it.
// EnsureProfile, Grant, Revoke and DeleteProfile are for the optional
// AppContainer mode.
//
// # The token
//
//   - It is a restricted copy of the token of the daemon
//     (CreateRestrictedToken with DISABLE_MAX_PRIVILEGE). The token keeps
//     only SeChangeNotifyPrivilege; all other privileges are removed.
//   - BUILTIN\Administrators and S-1-5-114 (a local account that is a
//     member of Administrators) are deny-only. They never give access.
//   - The token has restricting SIDs: the user SID, the logon SID,
//     Everyone, Authenticated Users, INTERACTIVE, BUILTIN\Users and
//     RESTRICTED. Windows checks each access a second time against these
//     SIDs. So the helper cannot use an object that only another group of
//     the user, for example a domain group, may open.
//   - Because the token is restricted, the peer check of the daemon API
//     (winsec.Info.CheckSameUser) refuses the helper.
//   - The integrity level is Medium. When the daemon runs at a lower
//     level, the helper keeps that lower level.
//   - The owner of new objects is the user, and the default access list
//     gives access to the user and to LocalSystem only. This also applies
//     when the daemon runs elevated.
//
// # The job object
//
//   - JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE: Windows ends all processes of
//     the job when the last handle to the job closes.
//   - JOB_OBJECT_LIMIT_ACTIVE_PROCESS: at most DefaultActiveProcesses (2)
//     processes run in the job, the helper and openvmm.exe. A console
//     program with a console also has a conhost.exe process in the job, so
//     Start and the helper start each program with no console.
//   - JOB_OBJECT_LIMIT_JOB_MEMORY: the processes of the job together can
//     commit at most Config.MemoryLimit bytes. JobMemory gives the guest
//     memory plus MemoryHeadroom (1 GiB).
//   - JOB_OBJECT_LIMIT_DIE_ON_UNHANDLED_EXCEPTION: a crash ends the process
//     with no error dialogue.
//   - No JOB_OBJECT_LIMIT_BREAKAWAY_OK and no
//     JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK: a process cannot leave the job.
//   - All UI limits: no change of desktop, display settings, clipboard,
//     global atoms or system parameters, no exit of Windows, and no use of
//     USER handles (for example windows) of processes outside the job.
//   - The access list of the job gives the user only query and synchronise
//     access, and an OWNER RIGHTS entry removes the right of the owner to
//     change the access list. So the helper cannot get a handle that
//     changes the limits.
//
// # The job handle
//
// With Config.PassJob (a sandbox), the helper gets the only handle to the
// job. The handle has query and synchronise access only, and EnvJob tells
// the helper its value. The daemon closes its own handles after the
// start. So the job lives as long as the helper, and a daemon restart
// does not stop a sandbox. When the helper ends, Windows ends
// openvmm.exe. Without PassJob (a builder VM), the daemon keeps the job
// handle, so the jail also ends when the daemon ends.
//
// When the daemon runs in a job that lets a child leave it, the helper
// leaves the job of the daemon (CREATE_BREAKAWAY_FROM_JOB). When the job
// of the daemon, or an outer job of it, does not allow this, the job of
// the helper is a nested job in the job of the daemon. Then the sandbox
// stops when that outer job ends.
//
// # The process
//
//   - The helper has no console (DETACHED_PROCESS) and no window.
//   - It inherits only its standard handles and the job handle
//     (PROC_THREAD_ATTRIBUTE_HANDLE_LIST). Standard input is the NUL
//     device.
//   - Its environment is Config.Env, plus SYSTEMROOT when Config.Env does
//     not have it (Windows needs it to load network libraries), plus
//     EnvJob.
//   - It starts suspended. It runs only after it is in the job.
//
// # AppContainer
//
// With Config.AppContainer, the helper also runs in an AppContainer with no
// capabilities (no network, no access to the files of the user). Then the
// token has no restricting SIDs, and Windows runs the process at Low
// integrity. The driver must give the AppContainer SID access to the files
// that the helper uses (Grant). The setting microvm.windows_appcontainer
// turns this mode on. It is off by default until the Windows spike shows
// that openvmm.exe works in it.
//
// # Limits
//
// Without an AppContainer, the jail is weaker than the jails on Linux and
// macOS:
//   - The helper keeps the file and network access of the user, because
//     the user SID is a restricting SID. A process that escapes from the
//     VM can read and change the files of the user and open network
//     connections. It can possibly read the entries of the user in
//     Credential Manager.
//   - The helper can open the other processes of the user at the same
//     integrity level, because their access lists give access to the user
//     SID. So a process that escapes from the VM can act as the user
//     through such a process. It can also get past the API peer check in
//     this way.
//   - A process in the job can ask a service, for example WMI or the Task
//     Scheduler, to start a program outside the job and its limits.
//   - The memory limit counts the memory that the processes commit. Guest
//     memory that openvmm.exe maps from a section object can count in a
//     different way.
//   - Grant writes an entry into the access list of each file in a folder.
//     For a large workspace this takes time, and the entries stay until
//     Revoke removes them.
//   - No Windows host has run this code yet. The Windows spike (check S7)
//     must show that WHP and openvmm.exe work in the jail.
//
// This package builds on all systems, so that the tests of its portable
// rules run everywhere. Start, IsHelper, Terminate, TakeJob and the
// AppContainer functions exist only on Windows.
package winjail
