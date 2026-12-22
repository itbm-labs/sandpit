#Requires -Version 7.2
<#
.SYNOPSIS
Runs the Sandpit Windows spike: checks S1 to S10 of OpenVMM on the Windows
Hypervisor Platform (WHP).

.DESCRIPTION
The spike boots the Sandpit guest kernel in openvmm.exe with a small test
init (internal/vmm/testdata/smokeinit). The script records the result of
each check in spike.json. Copy the results into
docs/design/windows-spike.md. That page also tells how to read them and
which fallback to choose when a check fails.

The script needs Windows 10 or 11 with WHP turned on, PowerShell 7.2 or
later, openvmm.exe and the guest kernel of the host architecture (vmlinux
on x64, Image on Arm64). It needs Go to build the test init, unless you
give a built init with -Init. It does not need administrator rights.

The script starts these VMs, one after the other:

  a         The main boot. Checks S1 to S6, S9 and S10.
  b         A second boot with the same share. Checks S6 (the file mode
            stays) and S10 (a second start time).
  jail-r    A boot under a restricted token and a job object (S7 a).
  jail-ac   A boot in an AppContainer with no capabilities (S7 b).

Each check gets one of these results: pass, fail, partial (a part of the
check passed, and a later run must do the rest), manual (a person must do
the check, see the page), skipped, or error (the script could not do the
check).

.PARAMETER Kernel
The guest kernel: vmlinux on x64, or Image on Arm64. Get it from the guest
artefacts of the release, or build it with packaging/guest/build-kernel.sh
on a Linux host of the same architecture.

.PARAMETER OpenVMM
The path of openvmm.exe. The default finds openvmm.exe in PATH.

.PARAMETER Init
A static Linux build of internal/vmm/testdata/smokeinit for the guest
architecture. When you do not give it, the script builds it with Go from
this repository.

.PARAMETER OutDir
The folder for the results. The script makes a new folder in it for each
run. Keep the path short: a socket path must not be longer than 107 bytes.
The default is %LOCALAPPDATA%\sandpit-spike.

.PARAMETER Cpus
The number of virtual CPUs of each VM.

.PARAMETER MemoryMiB
The memory of each VM in MiB.

.PARAMETER BootTimeoutSeconds
The time that each VM has to answer the first hello.

.PARAMETER TreeFiles
The number of files in the tree that check S6 walks. 0 makes no tree.

.PARAMETER UploadMiB
The quantity of data that check S4 sends to the guest.

.PARAMETER Checks
The checks to run. The default is all of them.

.PARAMETER ConsoleFile
Write the guest console to a file (--virtio-console file=...). The default
is a socket (--virtio-console listen=...), as the OpenVMM helper of
sandpit-vmm uses it.

.PARAMETER Acpi
On Arm64, boot in ACPI mode. The default on Arm64 is --device-tree.

.EXAMPLE
pwsh -File scripts\windows\spike.ps1 -Kernel C:\guest\vmlinux -OpenVMM C:\openvmm\openvmm.exe

.EXAMPLE
pwsh -File scripts\windows\spike.ps1 -Kernel C:\guest\Image -Init C:\guest\smokeinit -Checks S1,S2,S3
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)]
    [string]$Kernel,

    [string]$OpenVMM = 'openvmm.exe',

    [string]$Init = '',

    [string]$OutDir = '',

    [ValidateRange(1, 64)]
    [int]$Cpus = 2,

    [ValidateRange(256, 16384)]
    [int]$MemoryMiB = 1024,

    [ValidateRange(10, 600)]
    [int]$BootTimeoutSeconds = 90,

    [ValidateRange(0, 200000)]
    [int]$TreeFiles = 50000,

    [ValidateRange(1, 1024)]
    [int]$UploadMiB = 64,

    [ValidateSet('S1', 'S2', 'S3', 'S4', 'S5', 'S6', 'S7', 'S8', 'S9', 'S10')]
    [string[]]$Checks = @('S1', 'S2', 'S3', 'S4', 'S5', 'S6', 'S7', 'S8', 'S9', 'S10'),

    [switch]$ConsoleFile,

    [switch]$Acpi
)

Set-StrictMode -Version 3.0
$ErrorActionPreference = 'Stop'
$PSNativeCommandUseErrorActionPreference = $false

# The vsock port of the guest agent (guestproto.VsockPort).
$VsockPort = 1024
# The agent name of the test init in its hello answer.
$InitAgent = 'sandpit-smoke-init'
# The tag of the boot share and of the read-write share. The test init
# mounts the read-write share m0 on /mnt.
$BootTag = 'sandpit-boot'
$ShareTag = 'm0'
# The serial numbers of the two disks (guestproto.DiskSerialBase and
# guestproto.DiskSerialRW).
$SerialBase = 'sandpit-base'
$SerialRW = 'sandpit-rw'
# The longest socket path that Windows accepts (UNIX_PATH_MAX is 108 bytes
# with the terminating zero).
$MaxSocketPath = 107
# Limits for data from the guest and from openvmm.exe. All of it is
# untrusted.
$MaxConsoleBytes = 4MB
$MaxGuestAnswer = 64KB
$MaxYamuxData = 256KB
# The initial receive window of each yamux stream.
$YamuxWindow = 256KB
# The generic credential that check S7 uses to see whether a jailed process
# can read Credential Manager.
$ProbeTarget = 'sandpit-spike-probe'
# The targets of check S4 for the network over vsock.
$TargetMbit = 300
$TargetRttMs = 2.0
# The last socket error. The script shows it when a VM gives no hello.
$LastSocketError = ''

$NativeSource = @'
using System;
using System.Runtime.InteropServices;
using System.Text;

namespace SandpitSpike
{
    // JailedProcess is a process that Native.Start started in a job object.
    // When the job handle closes, Windows ends the process.
    public sealed class JailedProcess : IDisposable
    {
        internal IntPtr process;
        internal IntPtr job;
        internal IntPtr stdinWrite;

        public int Id { get; internal set; }

        public bool WaitForExit(int milliseconds)
        {
            return Native.WaitForSingleObject(process, (uint)milliseconds) == 0;
        }

        public int ExitCode
        {
            get
            {
                uint code;
                if (!Native.GetExitCodeProcess(process, out code))
                {
                    return -1;
                }
                return unchecked((int)code);
            }
        }

        // CloseStdin closes the write end of the standard input pipe. The
        // process then reads the end of its input.
        public void CloseStdin()
        {
            Native.CloseIfSet(ref stdinWrite);
        }

        public void Kill()
        {
            if (job != IntPtr.Zero)
            {
                Native.TerminateJobObject(job, 1);
            }
        }

        public void Dispose()
        {
            Native.CloseIfSet(ref stdinWrite);
            Native.CloseIfSet(ref job);
            Native.CloseIfSet(ref process);
        }
    }

    public static class Native
    {
        const uint HANDLE_FLAG_INHERIT = 0x1;
        const uint GENERIC_WRITE = 0x40000000;
        const uint FILE_SHARE_READ = 0x1;
        const uint FILE_SHARE_WRITE = 0x2;
        const uint CREATE_ALWAYS = 2;
        const uint FILE_ATTRIBUTE_NORMAL = 0x80;
        const int STARTF_USESTDHANDLES = 0x100;
        const uint CREATE_SUSPENDED = 0x4;
        const uint CREATE_UNICODE_ENVIRONMENT = 0x400;
        const uint EXTENDED_STARTUPINFO_PRESENT = 0x80000;
        const uint CREATE_NO_WINDOW = 0x08000000;
        const int PROC_THREAD_ATTRIBUTE_HANDLE_LIST = 0x00020002;
        const int PROC_THREAD_ATTRIBUTE_SECURITY_CAPABILITIES = 0x00020009;
        const int JobObjectBasicUIRestrictions = 4;
        const int JobObjectExtendedLimitInformation = 9;
        const uint JOB_OBJECT_LIMIT_ACTIVE_PROCESS = 0x8;
        const uint JOB_OBJECT_LIMIT_JOB_MEMORY = 0x200;
        const uint JOB_OBJECT_LIMIT_DIE_ON_UNHANDLED_EXCEPTION = 0x400;
        const uint JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE = 0x2000;
        const uint JOB_OBJECT_UILIMIT_ALL = 0xFF;
        const uint TOKEN_ASSIGN_PRIMARY = 0x1;
        const uint TOKEN_DUPLICATE = 0x2;
        const uint TOKEN_QUERY = 0x8;
        const uint TOKEN_ADJUST_DEFAULT = 0x80;
        const uint DISABLE_MAX_PRIVILEGE = 0x1;
        const int TokenIntegrityLevel = 25;
        const uint SE_GROUP_INTEGRITY = 0x20;
        static readonly IntPtr INVALID_HANDLE_VALUE = new IntPtr(-1);

        [StructLayout(LayoutKind.Sequential)]
        struct SECURITY_ATTRIBUTES
        {
            public int nLength;
            public IntPtr lpSecurityDescriptor;
            public int bInheritHandle;
        }

        [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)]
        struct STARTUPINFO
        {
            public int cb;
            public string lpReserved;
            public string lpDesktop;
            public string lpTitle;
            public int dwX;
            public int dwY;
            public int dwXSize;
            public int dwYSize;
            public int dwXCountChars;
            public int dwYCountChars;
            public int dwFillAttribute;
            public int dwFlags;
            public short wShowWindow;
            public short cbReserved2;
            public IntPtr lpReserved2;
            public IntPtr hStdInput;
            public IntPtr hStdOutput;
            public IntPtr hStdError;
        }

        [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)]
        struct STARTUPINFOEX
        {
            public STARTUPINFO StartupInfo;
            public IntPtr lpAttributeList;
        }

        [StructLayout(LayoutKind.Sequential)]
        struct PROCESS_INFORMATION
        {
            public IntPtr hProcess;
            public IntPtr hThread;
            public int dwProcessId;
            public int dwThreadId;
        }

        [StructLayout(LayoutKind.Sequential)]
        struct SID_AND_ATTRIBUTES
        {
            public IntPtr Sid;
            public uint Attributes;
        }

        [StructLayout(LayoutKind.Sequential)]
        struct TOKEN_MANDATORY_LABEL
        {
            public SID_AND_ATTRIBUTES Label;
        }

        [StructLayout(LayoutKind.Sequential)]
        struct JOBOBJECT_BASIC_LIMIT_INFORMATION
        {
            public long PerProcessUserTimeLimit;
            public long PerJobUserTimeLimit;
            public uint LimitFlags;
            public UIntPtr MinimumWorkingSetSize;
            public UIntPtr MaximumWorkingSetSize;
            public uint ActiveProcessLimit;
            public UIntPtr Affinity;
            public uint PriorityClass;
            public uint SchedulingClass;
        }

        [StructLayout(LayoutKind.Sequential)]
        struct IO_COUNTERS
        {
            public ulong ReadOperationCount;
            public ulong WriteOperationCount;
            public ulong OtherOperationCount;
            public ulong ReadTransferCount;
            public ulong WriteTransferCount;
            public ulong OtherTransferCount;
        }

        [StructLayout(LayoutKind.Sequential)]
        struct JOBOBJECT_EXTENDED_LIMIT_INFORMATION
        {
            public JOBOBJECT_BASIC_LIMIT_INFORMATION BasicLimitInformation;
            public IO_COUNTERS IoInfo;
            public UIntPtr ProcessMemoryLimit;
            public UIntPtr JobMemoryLimit;
            public UIntPtr PeakProcessMemoryUsed;
            public UIntPtr PeakJobMemoryUsed;
        }

        [StructLayout(LayoutKind.Sequential)]
        struct JOBOBJECT_BASIC_UI_RESTRICTIONS
        {
            public uint UIRestrictionsClass;
        }

        [StructLayout(LayoutKind.Sequential)]
        struct SECURITY_CAPABILITIES
        {
            public IntPtr AppContainerSid;
            public IntPtr Capabilities;
            public uint CapabilityCount;
            public uint Reserved;
        }

        [DllImport("kernel32.dll", SetLastError = true)]
        internal static extern uint WaitForSingleObject(IntPtr handle, uint milliseconds);

        [DllImport("kernel32.dll", SetLastError = true)]
        internal static extern bool GetExitCodeProcess(IntPtr process, out uint exitCode);

        [DllImport("kernel32.dll", SetLastError = true)]
        internal static extern bool TerminateJobObject(IntPtr job, uint exitCode);

        [DllImport("kernel32.dll", SetLastError = true)]
        static extern bool TerminateProcess(IntPtr process, uint exitCode);

        [DllImport("kernel32.dll", SetLastError = true)]
        static extern bool CloseHandle(IntPtr handle);

        [DllImport("kernel32.dll")]
        static extern IntPtr GetCurrentProcess();

        [DllImport("kernel32.dll")]
        static extern IntPtr LocalFree(IntPtr memory);

        [DllImport("kernel32.dll", SetLastError = true)]
        static extern bool CreatePipe(out IntPtr readPipe, out IntPtr writePipe, ref SECURITY_ATTRIBUTES attributes, uint size);

        [DllImport("kernel32.dll", SetLastError = true)]
        static extern bool SetHandleInformation(IntPtr handle, uint mask, uint flags);

        [DllImport("kernel32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
        static extern IntPtr CreateFile(string name, uint access, uint share, ref SECURITY_ATTRIBUTES attributes, uint disposition, uint flags, IntPtr template);

        [DllImport("kernel32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
        static extern IntPtr CreateJobObject(IntPtr attributes, string name);

        [DllImport("kernel32.dll", SetLastError = true)]
        static extern bool SetInformationJobObject(IntPtr job, int infoClass, IntPtr info, uint length);

        [DllImport("kernel32.dll", SetLastError = true)]
        static extern bool AssignProcessToJobObject(IntPtr job, IntPtr process);

        [DllImport("kernel32.dll", SetLastError = true)]
        static extern uint ResumeThread(IntPtr thread);

        [DllImport("kernel32.dll", SetLastError = true)]
        static extern bool InitializeProcThreadAttributeList(IntPtr list, int count, int flags, ref IntPtr size);

        [DllImport("kernel32.dll", SetLastError = true)]
        static extern bool UpdateProcThreadAttribute(IntPtr list, uint flags, IntPtr attribute, IntPtr value, IntPtr size, IntPtr previousValue, IntPtr returnSize);

        [DllImport("kernel32.dll")]
        static extern void DeleteProcThreadAttributeList(IntPtr list);

        [DllImport("kernel32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
        static extern bool CreateProcess(string applicationName, StringBuilder commandLine, IntPtr processAttributes, IntPtr threadAttributes, bool inheritHandles, uint creationFlags, IntPtr environment, string currentDirectory, ref STARTUPINFOEX startupInfo, out PROCESS_INFORMATION processInformation);

        [DllImport("advapi32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
        static extern bool CreateProcessAsUser(IntPtr token, string applicationName, StringBuilder commandLine, IntPtr processAttributes, IntPtr threadAttributes, bool inheritHandles, uint creationFlags, IntPtr environment, string currentDirectory, ref STARTUPINFOEX startupInfo, out PROCESS_INFORMATION processInformation);

        [DllImport("advapi32.dll", SetLastError = true)]
        static extern bool OpenProcessToken(IntPtr process, uint access, out IntPtr token);

        [DllImport("advapi32.dll", SetLastError = true)]
        static extern bool CreateRestrictedToken(IntPtr existingToken, uint flags, uint disableSidCount, SID_AND_ATTRIBUTES[] sidsToDisable, uint deletePrivilegeCount, IntPtr privilegesToDelete, uint restrictedSidCount, IntPtr sidsToRestrict, out IntPtr newToken);

        [DllImport("advapi32.dll", SetLastError = true)]
        static extern bool SetTokenInformation(IntPtr token, int infoClass, ref TOKEN_MANDATORY_LABEL info, uint length);

        [DllImport("advapi32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
        static extern bool ConvertStringSidToSid(string text, out IntPtr sid);

        [DllImport("advapi32.dll", SetLastError = true, CharSet = CharSet.Unicode)]
        static extern bool ConvertSidToStringSid(IntPtr sid, out IntPtr text);

        [DllImport("advapi32.dll")]
        static extern uint GetLengthSid(IntPtr sid);

        [DllImport("advapi32.dll")]
        static extern IntPtr FreeSid(IntPtr sid);

        [DllImport("userenv.dll", CharSet = CharSet.Unicode)]
        static extern int CreateAppContainerProfile(string name, string displayName, string description, IntPtr capabilities, uint capabilityCount, out IntPtr sid);

        [DllImport("userenv.dll", CharSet = CharSet.Unicode)]
        static extern int DeriveAppContainerSidFromAppContainerName(string name, out IntPtr sid);

        [DllImport("userenv.dll", CharSet = CharSet.Unicode)]
        static extern int DeleteAppContainerProfile(string name);

        [DllImport("WinHvPlatform.dll")]
        static extern int WHvGetCapability(int code, out int buffer, uint size, out uint written);

        internal static void CloseIfSet(ref IntPtr handle)
        {
            if (handle != IntPtr.Zero)
            {
                CloseHandle(handle);
                handle = IntPtr.Zero;
            }
        }

        static Exception Failure(string what)
        {
            int code = Marshal.GetLastWin32Error();
            return new InvalidOperationException(what + " failed with Windows error " + code);
        }

        // WhpStatus tells whether the hypervisor of WHP is present, as
        // WHvGetCapability(WHvCapabilityCodeHypervisorPresent) gives it.
        public static string WhpStatus()
        {
            try
            {
                int present;
                uint written;
                int hr = WHvGetCapability(0, out present, 4, out written);
                if (hr != 0)
                {
                    return "error 0x" + hr.ToString("x8");
                }
                return present != 0 ? "present" : "absent";
            }
            catch (DllNotFoundException)
            {
                return "absent (no WinHvPlatform.dll)";
            }
            catch (EntryPointNotFoundException)
            {
                return "absent (no WHvGetCapability)";
            }
        }

        // AppContainerSid makes the AppContainer profile, or finds it when it
        // exists, and gives its SID. The profile has no capabilities.
        public static string AppContainerSid(string name)
        {
            IntPtr sid;
            int hr = CreateAppContainerProfile(name, name, "Sandpit spike", IntPtr.Zero, 0, out sid);
            if (hr == unchecked((int)0x800700B7))
            {
                hr = DeriveAppContainerSidFromAppContainerName(name, out sid);
            }
            if (hr != 0)
            {
                throw new InvalidOperationException("CreateAppContainerProfile failed with HRESULT 0x" + hr.ToString("x8"));
            }
            try
            {
                IntPtr text;
                if (!ConvertSidToStringSid(sid, out text))
                {
                    throw Failure("ConvertSidToStringSid");
                }
                try
                {
                    return Marshal.PtrToStringUni(text);
                }
                finally
                {
                    LocalFree(text);
                }
            }
            finally
            {
                FreeSid(sid);
            }
        }

        public static void DeleteAppContainer(string name)
        {
            DeleteAppContainerProfile(name);
        }

        // RestrictedToken makes a primary token from the token of this
        // process: all privileges except SeChangeNotifyPrivilege are removed,
        // BUILTIN\Administrators and "Local account and member of
        // Administrators group" (S-1-5-114) are deny-only, and the integrity
        // level is Medium.
        static IntPtr RestrictedToken()
        {
            IntPtr self = IntPtr.Zero;
            IntPtr restricted = IntPtr.Zero;
            IntPtr admins = IntPtr.Zero;
            IntPtr local = IntPtr.Zero;
            IntPtr medium = IntPtr.Zero;
            try
            {
                if (!OpenProcessToken(GetCurrentProcess(), TOKEN_ASSIGN_PRIMARY | TOKEN_DUPLICATE | TOKEN_QUERY | TOKEN_ADJUST_DEFAULT, out self))
                {
                    throw Failure("OpenProcessToken");
                }
                if (!ConvertStringSidToSid("S-1-5-32-544", out admins) || !ConvertStringSidToSid("S-1-5-114", out local))
                {
                    throw Failure("ConvertStringSidToSid");
                }
                SID_AND_ATTRIBUTES[] disable = new SID_AND_ATTRIBUTES[2];
                disable[0].Sid = admins;
                disable[1].Sid = local;
                if (!CreateRestrictedToken(self, DISABLE_MAX_PRIVILEGE, 2, disable, 0, IntPtr.Zero, 0, IntPtr.Zero, out restricted))
                {
                    throw Failure("CreateRestrictedToken");
                }
                if (!ConvertStringSidToSid("S-1-16-8192", out medium))
                {
                    throw Failure("ConvertStringSidToSid");
                }
                TOKEN_MANDATORY_LABEL label = new TOKEN_MANDATORY_LABEL();
                label.Label.Sid = medium;
                label.Label.Attributes = SE_GROUP_INTEGRITY;
                uint length = (uint)Marshal.SizeOf(typeof(TOKEN_MANDATORY_LABEL)) + GetLengthSid(medium);
                if (!SetTokenInformation(restricted, TokenIntegrityLevel, ref label, length))
                {
                    throw Failure("SetTokenInformation");
                }
                IntPtr result = restricted;
                restricted = IntPtr.Zero;
                return result;
            }
            finally
            {
                CloseIfSet(ref self);
                CloseIfSet(ref restricted);
                if (admins != IntPtr.Zero) LocalFree(admins);
                if (local != IntPtr.Zero) LocalFree(local);
                if (medium != IntPtr.Zero) LocalFree(medium);
            }
        }

        static void SetJobLimits(IntPtr job, long memoryLimit, int activeProcesses, bool strict)
        {
            JOBOBJECT_EXTENDED_LIMIT_INFORMATION info = new JOBOBJECT_EXTENDED_LIMIT_INFORMATION();
            uint flags = JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE;
            if (memoryLimit > 0)
            {
                flags |= JOB_OBJECT_LIMIT_JOB_MEMORY;
                info.JobMemoryLimit = new UIntPtr((ulong)memoryLimit);
            }
            if (activeProcesses > 0)
            {
                flags |= JOB_OBJECT_LIMIT_ACTIVE_PROCESS;
                info.BasicLimitInformation.ActiveProcessLimit = (uint)activeProcesses;
            }
            if (strict)
            {
                flags |= JOB_OBJECT_LIMIT_DIE_ON_UNHANDLED_EXCEPTION;
            }
            info.BasicLimitInformation.LimitFlags = flags;
            int size = Marshal.SizeOf(typeof(JOBOBJECT_EXTENDED_LIMIT_INFORMATION));
            IntPtr buffer = Marshal.AllocHGlobal(size);
            try
            {
                Marshal.StructureToPtr(info, buffer, false);
                if (!SetInformationJobObject(job, JobObjectExtendedLimitInformation, buffer, (uint)size))
                {
                    throw Failure("SetInformationJobObject (limits)");
                }
            }
            finally
            {
                Marshal.FreeHGlobal(buffer);
            }
            if (!strict)
            {
                return;
            }
            JOBOBJECT_BASIC_UI_RESTRICTIONS ui = new JOBOBJECT_BASIC_UI_RESTRICTIONS();
            ui.UIRestrictionsClass = JOB_OBJECT_UILIMIT_ALL;
            size = Marshal.SizeOf(typeof(JOBOBJECT_BASIC_UI_RESTRICTIONS));
            buffer = Marshal.AllocHGlobal(size);
            try
            {
                Marshal.StructureToPtr(ui, buffer, false);
                if (!SetInformationJobObject(job, JobObjectBasicUIRestrictions, buffer, (uint)size))
                {
                    throw Failure("SetInformationJobObject (UI limits)");
                }
            }
            finally
            {
                Marshal.FreeHGlobal(buffer);
            }
        }

        // Start starts exe in a new job object. The process inherits only
        // two handles: the read end of a pipe as standard input, and the
        // file logPath (made new) as standard output and standard error.
        //
        // mode is one of these:
        //   plain         The token of this process. The job only ends the
        //                 process when the job handle closes.
        //   restricted    The token of RestrictedToken, and a job with the
        //                 memory limit, the active process limit and all UI
        //                 limits.
        //   appcontainer  The AppContainer appContainerSid with no
        //                 capabilities, and the same job limits.
        public static JailedProcess Start(string exe, string commandLine, string directory, string logPath, string mode, string appContainerSid, long memoryLimit, int activeProcesses)
        {
            bool restricted = mode == "restricted";
            bool appContainer = mode == "appcontainer";
            if (!restricted && !appContainer && mode != "plain")
            {
                throw new ArgumentException("unknown mode " + mode);
            }
            IntPtr token = IntPtr.Zero;
            IntPtr stdinRead = IntPtr.Zero;
            IntPtr stdinWrite = IntPtr.Zero;
            IntPtr log = IntPtr.Zero;
            IntPtr job = IntPtr.Zero;
            IntPtr attributes = IntPtr.Zero;
            bool attributesReady = false;
            IntPtr handles = IntPtr.Zero;
            IntPtr capabilities = IntPtr.Zero;
            IntPtr containerSid = IntPtr.Zero;
            PROCESS_INFORMATION pi = new PROCESS_INFORMATION();
            try
            {
                SECURITY_ATTRIBUTES sa = new SECURITY_ATTRIBUTES();
                sa.nLength = Marshal.SizeOf(typeof(SECURITY_ATTRIBUTES));
                sa.bInheritHandle = 1;
                if (!CreatePipe(out stdinRead, out stdinWrite, ref sa, 0))
                {
                    throw Failure("CreatePipe");
                }
                if (!SetHandleInformation(stdinWrite, HANDLE_FLAG_INHERIT, 0))
                {
                    throw Failure("SetHandleInformation");
                }
                log = CreateFile(logPath, GENERIC_WRITE, FILE_SHARE_READ | FILE_SHARE_WRITE, ref sa, CREATE_ALWAYS, FILE_ATTRIBUTE_NORMAL, IntPtr.Zero);
                if (log == INVALID_HANDLE_VALUE)
                {
                    log = IntPtr.Zero;
                    throw Failure("CreateFile " + logPath);
                }
                job = CreateJobObject(IntPtr.Zero, null);
                if (job == IntPtr.Zero)
                {
                    throw Failure("CreateJobObject");
                }
                bool strict = restricted || appContainer;
                SetJobLimits(job, strict ? memoryLimit : 0, strict ? activeProcesses : 0, strict);

                int count = appContainer ? 2 : 1;
                IntPtr size = IntPtr.Zero;
                InitializeProcThreadAttributeList(IntPtr.Zero, count, 0, ref size);
                attributes = Marshal.AllocHGlobal(size);
                if (!InitializeProcThreadAttributeList(attributes, count, 0, ref size))
                {
                    throw Failure("InitializeProcThreadAttributeList");
                }
                attributesReady = true;
                handles = Marshal.AllocHGlobal(2 * IntPtr.Size);
                Marshal.WriteIntPtr(handles, 0, stdinRead);
                Marshal.WriteIntPtr(handles, IntPtr.Size, log);
                if (!UpdateProcThreadAttribute(attributes, 0, (IntPtr)PROC_THREAD_ATTRIBUTE_HANDLE_LIST, handles, (IntPtr)(2 * IntPtr.Size), IntPtr.Zero, IntPtr.Zero))
                {
                    throw Failure("UpdateProcThreadAttribute (handle list)");
                }
                if (appContainer)
                {
                    if (!ConvertStringSidToSid(appContainerSid, out containerSid))
                    {
                        throw Failure("ConvertStringSidToSid");
                    }
                    SECURITY_CAPABILITIES sc = new SECURITY_CAPABILITIES();
                    sc.AppContainerSid = containerSid;
                    int scSize = Marshal.SizeOf(typeof(SECURITY_CAPABILITIES));
                    capabilities = Marshal.AllocHGlobal(scSize);
                    Marshal.StructureToPtr(sc, capabilities, false);
                    if (!UpdateProcThreadAttribute(attributes, 0, (IntPtr)PROC_THREAD_ATTRIBUTE_SECURITY_CAPABILITIES, capabilities, (IntPtr)scSize, IntPtr.Zero, IntPtr.Zero))
                    {
                        throw Failure("UpdateProcThreadAttribute (security capabilities)");
                    }
                }

                STARTUPINFOEX si = new STARTUPINFOEX();
                si.StartupInfo.cb = Marshal.SizeOf(typeof(STARTUPINFOEX));
                si.StartupInfo.dwFlags = STARTF_USESTDHANDLES;
                si.StartupInfo.hStdInput = stdinRead;
                si.StartupInfo.hStdOutput = log;
                si.StartupInfo.hStdError = log;
                si.lpAttributeList = attributes;
                uint flags = CREATE_SUSPENDED | CREATE_UNICODE_ENVIRONMENT | EXTENDED_STARTUPINFO_PRESENT | CREATE_NO_WINDOW;
                StringBuilder cmd = new StringBuilder(commandLine);
                bool created;
                if (restricted)
                {
                    token = RestrictedToken();
                    created = CreateProcessAsUser(token, exe, cmd, IntPtr.Zero, IntPtr.Zero, true, flags, IntPtr.Zero, directory, ref si, out pi);
                }
                else
                {
                    created = CreateProcess(exe, cmd, IntPtr.Zero, IntPtr.Zero, true, flags, IntPtr.Zero, directory, ref si, out pi);
                }
                if (!created)
                {
                    throw Failure(restricted ? "CreateProcessAsUser" : "CreateProcess");
                }
                if (!AssignProcessToJobObject(job, pi.hProcess))
                {
                    Exception e = Failure("AssignProcessToJobObject");
                    TerminateProcess(pi.hProcess, 1);
                    throw e;
                }
                if (ResumeThread(pi.hThread) == uint.MaxValue)
                {
                    Exception e = Failure("ResumeThread");
                    TerminateJobObject(job, 1);
                    throw e;
                }
                JailedProcess p = new JailedProcess();
                p.process = pi.hProcess;
                pi.hProcess = IntPtr.Zero;
                p.job = job;
                job = IntPtr.Zero;
                p.stdinWrite = stdinWrite;
                stdinWrite = IntPtr.Zero;
                p.Id = pi.dwProcessId;
                return p;
            }
            finally
            {
                CloseIfSet(ref pi.hThread);
                CloseIfSet(ref pi.hProcess);
                CloseIfSet(ref stdinRead);
                CloseIfSet(ref stdinWrite);
                CloseIfSet(ref log);
                CloseIfSet(ref token);
                CloseIfSet(ref job);
                if (attributesReady)
                {
                    DeleteProcThreadAttributeList(attributes);
                }
                if (attributes != IntPtr.Zero) Marshal.FreeHGlobal(attributes);
                if (handles != IntPtr.Zero) Marshal.FreeHGlobal(handles);
                if (capabilities != IntPtr.Zero) Marshal.FreeHGlobal(capabilities);
                if (containerSid != IntPtr.Zero) LocalFree(containerSid);
            }
        }
    }
}
'@

# --- Text and bytes -------------------------------------------------------

# Get-CleanText replaces control characters and bidirectional format
# characters with "?", and cuts the text to Max characters. Use it on all
# text from the guest and from openvmm.exe before the script shows or
# records it.
function Get-CleanText {
    param([AllowNull()][string]$Text, [int]$Max = 512)
    if ([string]::IsNullOrEmpty($Text)) {
        return ''
    }
    $sb = [System.Text.StringBuilder]::new()
    foreach ($ch in $Text.ToCharArray()) {
        if ($sb.Length -ge $Max) {
            break
        }
        $code = [int]$ch
        $bad = [char]::IsControl($ch) -or
            ($code -ge 0x202A -and $code -le 0x202E) -or
            ($code -ge 0x2066 -and $code -le 0x2069) -or
            $code -eq 0x200E -or $code -eq 0x200F -or $code -eq 0x061C -or
            $code -eq 0x2028 -or $code -eq 0x2029
        if ($bad) {
            [void]$sb.Append('?')
        } else {
            [void]$sb.Append($ch)
        }
    }
    return $sb.ToString()
}

function Get-UInt32BE {
    param([byte[]]$Buffer, [int]$Offset)
    return ([long]$Buffer[$Offset] -shl 24) -bor ([long]$Buffer[$Offset + 1] -shl 16) -bor
        ([long]$Buffer[$Offset + 2] -shl 8) -bor [long]$Buffer[$Offset + 3]
}

function Set-UInt32BE {
    param([byte[]]$Buffer, [int]$Offset, [long]$Value)
    $Buffer[$Offset] = [byte](($Value -shr 24) -band 0xFF)
    $Buffer[$Offset + 1] = [byte](($Value -shr 16) -band 0xFF)
    $Buffer[$Offset + 2] = [byte](($Value -shr 8) -band 0xFF)
    $Buffer[$Offset + 3] = [byte]($Value -band 0xFF)
}

# ConvertTo-WindowsArgument quotes one argument for a Windows command line,
# with the rules of CommandLineToArgvW.
function ConvertTo-WindowsArgument {
    param([string]$Value)
    if ($Value.Length -gt 0 -and $Value -notmatch '[\s"]') {
        return $Value
    }
    $sb = [System.Text.StringBuilder]::new()
    [void]$sb.Append([char]'"')
    $slashes = 0
    foreach ($ch in $Value.ToCharArray()) {
        if ($ch -eq [char]'\') {
            $slashes++
        } elseif ($ch -eq [char]'"') {
            [void]$sb.Append([char]'\', 2 * $slashes + 1)
            [void]$sb.Append([char]'"')
            $slashes = 0
        } else {
            [void]$sb.Append([char]'\', $slashes)
            [void]$sb.Append($ch)
            $slashes = 0
        }
    }
    [void]$sb.Append([char]'\', 2 * $slashes)
    [void]$sb.Append([char]'"')
    return $sb.ToString()
}

# Get-Member0 gives the value of a property, or $null when the object does
# not have the property.
function Get-Member0 {
    param($Object, [string]$Name)
    if ($null -eq $Object) {
        return $null
    }
    $p = $Object.PSObject.Properties[$Name]
    if ($null -eq $p) {
        return $null
    }
    return $p.Value
}

# --- Sockets ----------------------------------------------------------------

function Connect-UnixSocket {
    param([string]$Path, [int]$TimeoutMs)
    $sock = [System.Net.Sockets.Socket]::new([System.Net.Sockets.AddressFamily]::Unix,
        [System.Net.Sockets.SocketType]::Stream, [System.Net.Sockets.ProtocolType]::Unspecified)
    try {
        $sock.Connect([System.Net.Sockets.UnixDomainSocketEndPoint]::new($Path))
    } catch {
        $script:LastSocketError = Get-CleanText $_.Exception.Message 200
        $sock.Dispose()
        return $null
    }
    $sock.ReceiveTimeout = $TimeoutMs
    $sock.SendTimeout = $TimeoutMs
    return $sock
}

function Read-SocketBytes {
    param([System.Net.Sockets.Socket]$Socket, [int]$Count)
    $buf = [byte[]]::new($Count)
    $off = 0
    while ($off -lt $Count) {
        $n = $Socket.Receive($buf, $off, $Count - $off, [System.Net.Sockets.SocketFlags]::None)
        if ($n -le 0) {
            throw 'the peer closed the connection'
        }
        $off += $n
    }
    return , $buf
}

function Send-SocketBytes {
    param([System.Net.Sockets.Socket]$Socket, [byte[]]$Buffer, [int]$Offset = 0, [int]$Count = -1)
    if ($Count -lt 0) {
        $Count = $Buffer.Length - $Offset
    }
    while ($Count -gt 0) {
        $n = $Socket.Send($Buffer, $Offset, $Count, [System.Net.Sockets.SocketFlags]::None)
        if ($n -le 0) {
            throw 'cannot send to the peer'
        }
        $Offset += $n
        $Count -= $n
    }
}

# Connect-HybridVsock connects to a vsock port of the guest through the
# hybrid vsock socket of OpenVMM (--virtio-vsock-path). The script writes
# "CONNECT <port>\n". OpenVMM answers "OK <host port>\n" when the guest
# accepts. The answer is untrusted: the script reads at most 64 bytes, one
# byte at a time, so that it does not read the data after the line.
function Connect-HybridVsock {
    param([string]$Base, [int]$Port, [int]$TimeoutMs)
    $sock = Connect-UnixSocket -Path $Base -TimeoutMs $TimeoutMs
    if ($null -eq $sock) {
        return $null
    }
    try {
        Send-SocketBytes -Socket $sock -Buffer ([System.Text.Encoding]::ASCII.GetBytes("CONNECT $Port`n"))
        $line = [System.Text.StringBuilder]::new()
        $one = [byte[]]::new(1)
        while ($true) {
            $n = $sock.Receive($one, 0, 1, [System.Net.Sockets.SocketFlags]::None)
            if ($n -le 0) {
                throw 'OpenVMM closed the connection before the OK line'
            }
            if ($one[0] -eq 10) {
                break
            }
            if ($line.Length -ge 64) {
                throw 'the OK line is longer than 64 bytes'
            }
            [void]$line.Append([char]$one[0])
        }
        $reply = $line.ToString()
        # -cnotmatch: the match is case-sensitive, so "ok 1" is refused.
        if ($reply -cnotmatch '^OK [0-9]{1,10}$') {
            throw ('the answer is not "OK <port>": ' + (Get-CleanText $reply 64))
        }
        return [pscustomobject]@{ Socket = $sock; Reply = $reply }
    } catch {
        $script:LastSocketError = Get-CleanText $_.Exception.Message 200
        $sock.Dispose()
        return $null
    }
}

# --- yamux and guestproto ---------------------------------------------------
#
# The guest agent protocol (internal/guestproto) runs yamux over the vsock
# connection. The script is the yamux client: it opens streams 1, 3, 5 ...
# Each call opens a stream, writes one guestproto frame (a 4-byte
# big-endian length and JSON) and reads one frame. A yamux header is 12
# bytes: version 0, type, flags (2 bytes), stream ID (4 bytes) and length
# (4 bytes). Types: 0 data, 1 window update, 2 ping, 3 go away. Flags: 1
# SYN, 2 ACK, 4 FIN, 8 RST.

function New-YamuxSession {
    param([System.Net.Sockets.Socket]$Socket)
    # A call can wait for the guest. The deadlines of the calls are shorter.
    $Socket.ReceiveTimeout = 30000
    return @{
        Socket  = $Socket
        NextId  = [long]1
        Windows = @{}
        Data    = @{}
        Fin     = @{}
        Pongs   = @{}
    }
}

function Send-YamuxFrame {
    param($Session, [int]$Type, [int]$Flags, [long]$StreamId, [long]$Length, [byte[]]$Data = $null, [int]$Offset = 0)
    $h = [byte[]]::new(12)
    $h[1] = [byte]$Type
    $h[2] = [byte](($Flags -shr 8) -band 0xFF)
    $h[3] = [byte]($Flags -band 0xFF)
    Set-UInt32BE -Buffer $h -Offset 4 -Value $StreamId
    Set-UInt32BE -Buffer $h -Offset 8 -Value $Length
    Send-SocketBytes -Socket $Session.Socket -Buffer $h
    if ($Type -eq 0 -and $Length -gt 0) {
        Send-SocketBytes -Socket $Session.Socket -Buffer $Data -Offset $Offset -Count ([int]$Length)
    }
}

# Receive-YamuxFrame reads one frame and handles it. It answers the pings
# of the guest, adds window updates to the send window of the stream, and
# keeps the data of each stream.
function Receive-YamuxFrame {
    param($Session)
    $h = Read-SocketBytes -Socket $Session.Socket -Count 12
    if ($h[0] -ne 0) {
        throw "the guest sent yamux version $($h[0])"
    }
    $type = [int]$h[1]
    $flags = ([int]$h[2] -shl 8) -bor [int]$h[3]
    $id = Get-UInt32BE -Buffer $h -Offset 4
    $length = Get-UInt32BE -Buffer $h -Offset 8
    $key = [string]$id
    if ($type -eq 0) {
        if ($length -gt $MaxYamuxData) {
            throw "the guest sent a yamux data frame of $length bytes"
        }
        if (-not $Session.Data.ContainsKey($key)) {
            $Session.Data[$key] = [System.IO.MemoryStream]::new()
        }
        if ($length -gt 0) {
            $payload = Read-SocketBytes -Socket $Session.Socket -Count ([int]$length)
            $Session.Data[$key].Write($payload, 0, $payload.Length)
            if ($Session.Data[$key].Length -gt 4 + $MaxGuestAnswer) {
                throw 'the guest sent too much data on one stream'
            }
        }
    } elseif ($type -eq 1) {
        if ($Session.Windows.ContainsKey($key)) {
            $Session.Windows[$key] = [long]$Session.Windows[$key] + $length
        }
    } elseif ($type -eq 2) {
        if (($flags -band 1) -ne 0) {
            Send-YamuxFrame -Session $Session -Type 2 -Flags 2 -StreamId 0 -Length $length
        } elseif (($flags -band 2) -ne 0) {
            $Session.Pongs[[string]$length] = $true
        }
        return
    } elseif ($type -eq 3) {
        throw "the guest ended the yamux session with code $length"
    } else {
        throw "the guest sent the unknown yamux frame type $type"
    }
    if (($flags -band 12) -ne 0) {
        $Session.Fin[$key] = $true
    }
}

# Update-Yamux handles the frames that wait on the socket. The guest sends a
# yamux ping every 15 seconds, and it ends the session when the script does
# not answer.
function Update-Yamux {
    param($Session)
    if ($null -eq $Session) {
        return
    }
    while ($Session.Socket.Available -ge 12) {
        Receive-YamuxFrame -Session $Session
    }
}

# Open-GuestSession connects to the guest agent and starts a yamux session.
# It gives $null when the guest does not accept.
function Open-GuestSession {
    param([string]$Vsock)
    $dial = Connect-HybridVsock -Base $Vsock -Port $VsockPort -TimeoutMs 5000
    if ($null -eq $dial) {
        return $null
    }
    return New-YamuxSession -Socket $dial.Socket
}

# Invoke-GuestCall sends one guestproto request (JSON bytes) on a new
# stream and gives the answer as an object.
function Invoke-GuestCall {
    param($Session, [byte[]]$Json, [int]$TimeoutMs)
    $id = [long]$Session.NextId
    $Session.NextId = $id + 2
    $key = [string]$id
    $Session.Windows[$key] = [long]$YamuxWindow
    $Session.Data[$key] = [System.IO.MemoryStream]::new()
    $Session.Fin[$key] = $false
    $deadline = [DateTime]::UtcNow.AddMilliseconds($TimeoutMs)
    try {
        $frame = [byte[]]::new($Json.Length + 4)
        Set-UInt32BE -Buffer $frame -Offset 0 -Value $Json.Length
        [System.Array]::Copy($Json, 0, $frame, 4, $Json.Length)
        # A window update with SYN opens the stream.
        Send-YamuxFrame -Session $Session -Type 1 -Flags 1 -StreamId $id -Length 0
        $off = 0
        while ($off -lt $frame.Length) {
            while ([long]$Session.Windows[$key] -le 0) {
                if ($Session.Fin[$key]) {
                    throw 'the guest closed the stream'
                }
                if ([DateTime]::UtcNow -gt $deadline) {
                    throw 'the guest gave no send window in time'
                }
                Receive-YamuxFrame -Session $Session
            }
            $n = [Math]::Min([long]($frame.Length - $off), [Math]::Min([long]65536, [long]$Session.Windows[$key]))
            Send-YamuxFrame -Session $Session -Type 0 -Flags 0 -StreamId $id -Length $n -Data $frame -Offset $off
            $Session.Windows[$key] = [long]$Session.Windows[$key] - $n
            $off += [int]$n
        }
        $ms = $Session.Data[$key]
        $len = [long]-1
        while ($true) {
            if ($ms.Length -ge 4) {
                $len = Get-UInt32BE -Buffer ($ms.GetBuffer()) -Offset 0
                if ($len -gt $MaxGuestAnswer) {
                    throw "the answer of the guest has $len bytes"
                }
                if ($ms.Length -ge 4 + $len) {
                    break
                }
            }
            if ($Session.Fin[$key]) {
                throw 'the guest closed the stream before the answer'
            }
            if ([DateTime]::UtcNow -gt $deadline) {
                throw 'no answer from the guest in time'
            }
            Receive-YamuxFrame -Session $Session
        }
        $text = [System.Text.Encoding]::UTF8.GetString($ms.GetBuffer(), 4, [int]$len)
        # A window update with FIN closes the stream on this side.
        Send-YamuxFrame -Session $Session -Type 1 -Flags 4 -StreamId $id -Length 0
        return ($text | ConvertFrom-Json)
    } finally {
        $Session.Data.Remove($key)
        $Session.Windows.Remove($key)
        $Session.Fin.Remove($key)
    }
}

# Measure-YamuxPing sends Count yamux pings, one after the other, and gives
# the round trip times. The yamux layer of the guest answers a ping, so the
# time is the time of the vsock path and of the guest kernel.
function Measure-YamuxPing {
    param($Session, [int]$Count)
    $times = [System.Collections.Generic.List[double]]::new()
    for ($i = 1; $i -le $Count; $i++) {
        $key = [string]$i
        $Session.Pongs.Remove($key)
        $sw = [System.Diagnostics.Stopwatch]::StartNew()
        Send-YamuxFrame -Session $Session -Type 2 -Flags 1 -StreamId 0 -Length $i
        while (-not $Session.Pongs.ContainsKey($key)) {
            if ($sw.ElapsedMilliseconds -gt 5000) {
                throw 'no answer to a yamux ping in 5 seconds'
            }
            Receive-YamuxFrame -Session $Session
        }
        $sw.Stop()
        $times.Add($sw.Elapsed.TotalMilliseconds)
    }
    $sorted = $times.ToArray()
    [System.Array]::Sort($sorted)
    return [ordered]@{
        count  = $Count
        p50_ms = [Math]::Round($sorted[[int][Math]::Floor(($Count - 1) * 0.50)], 3)
        p95_ms = [Math]::Round($sorted[[int][Math]::Floor(($Count - 1) * 0.95)], 3)
        max_ms = [Math]::Round($sorted[$Count - 1], 3)
    }
}

# Measure-Upload sends about MiB mebibytes to the guest in hello requests
# of about 1 MB each (a guestproto frame can have 1 MiB). It measures the
# throughput from the host to the guest over vsock.
function Measure-Upload {
    param($Session, [int]$MiB)
    $json = [System.Text.Encoding]::UTF8.GetBytes('{"op":"hello","pad":"' + ('a' * 1000000) + '"}')
    $calls = [int][Math]::Max(1, [Math]::Ceiling($MiB * 1MB / $json.Length))
    $total = [long]0
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    for ($i = 0; $i -lt $calls; $i++) {
        $resp = Invoke-GuestCall -Session $Session -Json $json -TimeoutMs 30000
        if (-not (Get-Member0 $resp 'ok')) {
            throw 'the guest did not accept a large hello'
        }
        $total += $json.Length + 4
    }
    $sw.Stop()
    return [ordered]@{
        bytes  = $total
        calls  = $calls
        ms     = [long]$sw.ElapsedMilliseconds
        mbit_s = [Math]::Round($total * 8 / $sw.Elapsed.TotalSeconds / 1e6, 1)
    }
}

# --- Guest console ----------------------------------------------------------

# Update-Console copies the waiting console output into console.log. With
# --virtio-console listen=..., the script connects to the console socket
# when it appears.
function Update-Console {
    param($Run)
    if ($Run.ConsoleMode -ne 'listen') {
        return
    }
    if ($Run.ConsoleClosed) {
        return
    }
    if ($null -eq $Run.Console) {
        if (-not (Test-Path -LiteralPath $Run.ConsoleSocket)) {
            return
        }
        $Run.Console = Connect-UnixSocket -Path $Run.ConsoleSocket -TimeoutMs 1000
        if ($null -eq $Run.Console) {
            return
        }
    }
    try {
        while ($Run.Console.Available -gt 0) {
            $n = $Run.Console.Receive($Run.ConsoleBuffer, 0, $Run.ConsoleBuffer.Length, [System.Net.Sockets.SocketFlags]::None)
            if ($n -le 0) {
                break
            }
            if ($Run.ConsoleBytes + $n -le $MaxConsoleBytes) {
                $Run.ConsoleLog.Write($Run.ConsoleBuffer, 0, $n)
                $Run.ConsoleBytes = $Run.ConsoleBytes + $n
            }
        }
    } catch {
        # OpenVMM closed the console. Do not connect again.
        $Run.ConsoleClosed = $true
    }
}

# Read-TextFile reads at most Max bytes of a file that another process can
# still write.
function Read-TextFile {
    param([string]$Path, [long]$Max)
    if (-not (Test-Path -LiteralPath $Path)) {
        return ''
    }
    $fs = [System.IO.File]::Open($Path, [System.IO.FileMode]::Open, [System.IO.FileAccess]::Read, [System.IO.FileShare]::ReadWrite)
    try {
        $len = [int][Math]::Min($fs.Length, $Max)
        $bytes = [byte[]]::new($len)
        $read = 0
        while ($read -lt $len) {
            $n = $fs.Read($bytes, $read, $len - $read)
            if ($n -le 0) {
                break
            }
            $read += $n
        }
        return [System.Text.Encoding]::UTF8.GetString($bytes, 0, $read)
    } finally {
        $fs.Dispose()
    }
}

function Get-ConsoleText {
    param($Run)
    if ($null -ne $Run.ConsoleLog) {
        $Run.ConsoleLog.Flush()
    }
    return Read-TextFile -Path $Run.ConsoleLogPath -Max $MaxConsoleBytes
}

# Get-ConsoleFacts reads the kernel messages and the report lines of the
# test init from the console text.
function Get-ConsoleFacts {
    param([string]$Text)
    $facts = [ordered]@{
        bytes        = $Text.Length
        init_started = $false
        init_run     = $null
        init_error   = $null
        kernel_cpus  = $null
        root_error   = $null
        panic        = $null
        report       = [ordered]@{}
        disks        = @()
        report_done  = $false
    }
    $disks = [System.Collections.Generic.List[string]]::new()
    foreach ($line in ($Text -split "`r?`n")) {
        if ($line -match 'smp: Brought up \d+ nodes?, (\d+) CPUs?') {
            $facts.kernel_cpus = [int]$Matches[1]
        }
        if ($line -match 'Run (\S+) as init process') {
            $facts.init_run = Get-CleanText $Matches[1] 128
        }
        if ($line -match 'Failed to execute (\S+) \(error (-?\d+)\)') {
            $facts.init_error = Get-CleanText ($Matches[1] + ' error ' + $Matches[2]) 160
        }
        if ($line -match 'VFS: (Cannot open root device|Unable to mount root).*') {
            $facts.root_error = Get-CleanText $Matches[0] 200
        }
        if ($null -eq $facts.panic -and $line -match 'Kernel panic.*') {
            $facts.panic = Get-CleanText $Matches[0] 200
        }
        if ($line.Contains($InitAgent + ': started')) {
            $facts.init_started = $true
        }
        if ($line -match ($InitAgent + ': report (\S+) ?(.*)$')) {
            $key = Get-CleanText $Matches[1] 32
            $value = Get-CleanText $Matches[2].Trim() 200
            if ($key -eq 'disk') {
                if ($disks.Count -lt 16) {
                    $disks.Add($value)
                }
            } elseif ($key -eq 'done') {
                $facts.report_done = $true
            } elseif ($facts.report.Count -lt 32) {
                $facts.report[$key] = $value
            }
        }
    }
    $facts.disks = $disks.ToArray()
    return $facts
}

# --- Files for the VM -------------------------------------------------------

function New-SparseDisk {
    param([string]$Path, [long]$Size)
    $fs = [System.IO.File]::Create($Path)
    $fs.Dispose()
    # fsutil can need more rights. The disk works also when it is not sparse.
    $null = & fsutil.exe sparse setflag $Path 2>&1
    $fs = [System.IO.File]::Open($Path, [System.IO.FileMode]::Open, [System.IO.FileAccess]::ReadWrite)
    try {
        $fs.SetLength($Size)
    } finally {
        $fs.Dispose()
    }
}

# New-FileTree makes Files small files in folders of 100 under Root. The
# test init walks the tree with lstat (check S6).
function New-FileTree {
    param([string]$Root, [int]$Files)
    $bytes = [System.Text.Encoding]::ASCII.GetBytes("sandpit spike`n")
    [void][System.IO.Directory]::CreateDirectory($Root)
    $dir = $Root
    for ($i = 0; $i -lt $Files; $i++) {
        if ($i % 100 -eq 0) {
            $dir = [System.IO.Path]::Combine($Root, ('d{0:d4}' -f [int][Math]::Floor($i / 100)))
            [void][System.IO.Directory]::CreateDirectory($dir)
        }
        [System.IO.File]::WriteAllBytes([System.IO.Path]::Combine($dir, ('f{0:d3}.txt' -f ($i % 100))), $bytes)
    }
}

function Get-FileTail {
    param([string]$Path, [int]$Lines)
    $text = Read-TextFile -Path $Path -Max 1MB
    $all = @($text -split "`r?`n" | Where-Object { $_ -ne '' })
    $start = [Math]::Max(0, $all.Count - $Lines)
    $out = [System.Collections.Generic.List[string]]::new()
    for ($i = $start; $i -lt $all.Count; $i++) {
        $out.Add((Get-CleanText $all[$i] 300))
    }
    return , $out.ToArray()
}

# --- VM runs ----------------------------------------------------------------

# Stop-SpikeVM stops a VM that did not end by itself. It first closes the
# standard input of openvmm.exe: OpenVMM ends when its standard input ends
# and it is not a terminal. Then it ends the job.
function Stop-SpikeVM {
    param($Proc, $Run, [System.Collections.Generic.List[string]]$Errors)
    $Proc.CloseStdin()
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    while ($sw.ElapsedMilliseconds -lt 10000) {
        Update-Console -Run $Run
        if ($Proc.WaitForExit(100)) {
            return "stdin closed, exit code $($Proc.ExitCode)"
        }
    }
    $Errors.Add('openvmm.exe did not end in 10 seconds after its standard input closed')
    $Proc.Kill()
    [void]$Proc.WaitForExit(5000)
    return 'job ended'
}

# Invoke-SpikeBoot starts one VM, waits for the hello of the test init,
# runs the measurements, stops the VM and gives the results.
function Invoke-SpikeBoot {
    param(
        [string]$Name,
        [string]$Mode,
        [hashtable]$Ctx,
        [switch]$Measure,
        [string]$AppContainerSid = ''
    )
    Write-Host "Boot $Name ($Mode) ..."
    $dir = [System.IO.Path]::Combine($Ctx.RunDir, $Name)
    $boot = [System.IO.Path]::Combine($dir, 'boot')
    foreach ($sub in @('bin', 'dev', 'sys', 'mnt')) {
        [void][System.IO.Directory]::CreateDirectory([System.IO.Path]::Combine($boot, $sub))
    }
    Copy-Item -LiteralPath $Ctx.InitPath -Destination ([System.IO.Path]::Combine($boot, 'bin', 'sandpit-init'))
    $baseDisk = [System.IO.Path]::Combine($dir, 'base.img')
    $rwDisk = [System.IO.Path]::Combine($dir, 'disk.img')
    New-SparseDisk -Path $baseDisk -Size 64MB
    New-SparseDisk -Path $rwDisk -Size 64MB
    $vsock = [System.IO.Path]::Combine($dir, 'vsock.sock')
    $consoleSock = [System.IO.Path]::Combine($dir, 'console.sock')
    $consoleLog = [System.IO.Path]::Combine($dir, 'console.log')
    $vmmLog = [System.IO.Path]::Combine($dir, 'openvmm.log')
    foreach ($s in @($vsock, $consoleSock)) {
        if ([System.Text.Encoding]::UTF8.GetByteCount($s) -gt $MaxSocketPath) {
            throw "The socket path $s is longer than $MaxSocketPath bytes. Give a shorter -OutDir."
        }
    }

    $cmdline = @(
        'console=hvc0', "root=$BootTag", 'rootfstype=virtiofs', 'ro',
        'init=/bin/sandpit-init', 'panic=-1', 'nomodule', 'sandpit_spike=1'
    ) -join ' '
    $console = if ($Ctx.ConsoleMode -eq 'file') { "file=$consoleLog" } else { "listen=$consoleSock" }
    $argv = [System.Collections.Generic.List[string]]::new()
    foreach ($a in @(
            $Ctx.OpenVMM,
            '--single-process',
            '--hypervisor', 'whp',
            '-p', [string]$Ctx.Cpus,
            '-m', "$($Ctx.MemoryMiB)M",
            '--kernel', $Ctx.Kernel,
            '--cmdline', $cmdline,
            '--com1', 'none',
            '--virtio-console', $console,
            '--virtio-fs-bus', 'pci',
            '--virtio-fs', "$BootTag,$boot,ro",
            '--virtio-fs', "$ShareTag,$($Ctx.ShareDir),uid=1000,gid=1000,metadata",
            '--virtio-blk', "file:$baseDisk,ro,serial=$SerialBase",
            '--virtio-blk', "file:$rwDisk,serial=$SerialRW",
            '--virtio-vsock-bus', 'pci',
            '--virtio-vsock-path', $vsock,
            '--virtio-rng',
            '--guest-shutdown-action', 'exit',
            '--guest-reset-action', 'exit:3',
            '--guest-crash-action', 'exit:4')) {
        $argv.Add($a)
    }
    if ($Ctx.DeviceTree) {
        $argv.Add('--device-tree')
    }
    $quoted = [System.Collections.Generic.List[string]]::new()
    foreach ($a in $argv) {
        $quoted.Add((ConvertTo-WindowsArgument -Value $a))
    }
    $commandLine = $quoted -join ' '

    $errs = [System.Collections.Generic.List[string]]::new()
    $result = [ordered]@{
        name             = $Name
        mode             = $Mode
        argv             = $argv.ToArray()
        pid              = $null
        hello            = $false
        hello_ms         = $null
        agent            = $null
        protocol         = $null
        hybrid_reply     = $null
        connect_attempts = 0
        console          = $Ctx.ConsoleMode
        console_seen     = $false
        exit_code        = $null
        stop             = $null
        ping             = $null
        upload           = $null
        memory           = $null
        facts            = $null
        openvmm_log      = @()
        errors           = @()
    }
    $run = @{
        ConsoleMode    = $Ctx.ConsoleMode
        ConsoleSocket  = $consoleSock
        ConsoleLogPath = $consoleLog
        Console        = $null
        ConsoleLog     = $null
        ConsoleBuffer  = [byte[]]::new(65536)
        ConsoleBytes   = [long]0
        ConsoleClosed  = $false
    }
    $proc = $null
    $session = $null
    $attempts = 0
    try {
        if ($run.ConsoleMode -eq 'listen') {
            $run.ConsoleLog = [System.IO.File]::Open($consoleLog, [System.IO.FileMode]::Create, [System.IO.FileAccess]::Write, [System.IO.FileShare]::Read)
        }
        $memoryLimit = ([long]$Ctx.MemoryMiB + 1024) * 1MB
        $sw = [System.Diagnostics.Stopwatch]::StartNew()
        $proc = [SandpitSpike.Native]::Start($Ctx.OpenVMM, $commandLine, $dir, $vmmLog, $Mode, $AppContainerSid, $memoryLimit, 2)
        $result.pid = $proc.Id
        $helloJson = [System.Text.Encoding]::UTF8.GetBytes('{"op":"hello"}')
        while ($sw.Elapsed.TotalSeconds -lt $Ctx.BootTimeout) {
            Update-Console -Run $run
            if ($proc.WaitForExit(0)) {
                $errs.Add("openvmm.exe ended before the hello with exit code $($proc.ExitCode)")
                break
            }
            if (Test-Path -LiteralPath $vsock) {
                $attempts++
                $dial = Connect-HybridVsock -Base $vsock -Port $VsockPort -TimeoutMs 2000
                if ($null -ne $dial) {
                    $session = New-YamuxSession -Socket $dial.Socket
                    try {
                        $hello = Invoke-GuestCall -Session $session -Json $helloJson -TimeoutMs 10000
                        $result.hello_ms = [long]$sw.ElapsedMilliseconds
                        $result.hybrid_reply = $dial.Reply
                        $result.hello = [bool](Get-Member0 $hello 'ok')
                        $result.agent = Get-CleanText ([string](Get-Member0 $hello 'agent_version')) 64
                        $result.protocol = Get-Member0 $hello 'version'
                        break
                    } catch {
                        $script:LastSocketError = Get-CleanText $_.Exception.Message 200
                        $session.Socket.Dispose()
                        $session = $null
                    }
                }
            }
            Start-Sleep -Milliseconds 100
        }
        $result.connect_attempts = $attempts
        if ($null -eq $session) {
            $errs.Add("no hello in $($Ctx.BootTimeout) seconds; last connection error: $script:LastSocketError")
        } else {
            Write-Host "  hello after $($result.hello_ms) ms"
            # Wait for the share checks of the test init. Answer the yamux
            # pings of the guest while the script waits.
            $wait = [System.Diagnostics.Stopwatch]::StartNew()
            $done = $false
            while (-not $done -and $wait.Elapsed.TotalSeconds -lt $Ctx.ReportTimeout) {
                Update-Console -Run $run
                try {
                    Update-Yamux -Session $session
                } catch {
                    $errs.Add('yamux session: ' + (Get-CleanText $_.Exception.Message 200) + '; the script connects again')
                    $session.Socket.Dispose()
                    $session = Open-GuestSession -Vsock $vsock
                    if ($null -eq $session) {
                        $errs.Add("cannot connect again: $script:LastSocketError")
                        break
                    }
                }
                if ($proc.WaitForExit(0)) {
                    break
                }
                $done = (Get-ConsoleText -Run $run).Contains("${InitAgent}: report done")
                if (-not $done) {
                    Start-Sleep -Milliseconds 500
                }
            }
            if (-not $done) {
                $errs.Add("the test init wrote no ""report done"" line in $($Ctx.ReportTimeout) seconds")
            }
            if ($Measure) {
                try {
                    Write-Host '  yamux pings ...'
                    $result.ping = Measure-YamuxPing -Session $session -Count 200
                    Write-Host "  upload of $($Ctx.UploadMiB) MiB ..."
                    $result.upload = Measure-Upload -Session $session -MiB $Ctx.UploadMiB
                } catch {
                    $errs.Add('measurement: ' + (Get-CleanText $_.Exception.Message 200))
                }
            }
            $p = Get-Process -Id $proc.Id -ErrorAction SilentlyContinue
            if ($null -ne $p) {
                $result.memory = [ordered]@{
                    working_set_mib      = [Math]::Round($p.WorkingSet64 / 1MB, 1)
                    peak_working_set_mib = [Math]::Round($p.PeakWorkingSet64 / 1MB, 1)
                    private_mib          = [Math]::Round($p.PrivateMemorySize64 / 1MB, 1)
                }
            }
            # The answer of the shutdown can be lost when the VM ends first.
            try {
                $null = Invoke-GuestCall -Session $session -Json ([System.Text.Encoding]::UTF8.GetBytes('{"op":"shutdown"}')) -TimeoutMs 5000
            } catch {
            }
            $sw2 = [System.Diagnostics.Stopwatch]::StartNew()
            while (-not $proc.WaitForExit(100) -and $sw2.ElapsedMilliseconds -lt 30000) {
                Update-Console -Run $run
            }
        }
        if ($proc.WaitForExit(0)) {
            if ($null -eq $result.stop) {
                $result.stop = if ($result.hello) { 'guest power off' } else { 'openvmm.exe ended' }
            }
        } else {
            $result.stop = Stop-SpikeVM -Proc $proc -Run $run -Errors $errs
        }
        if ($proc.WaitForExit(0)) {
            $result.exit_code = $proc.ExitCode
        }
        Update-Console -Run $run
    } catch {
        $errs.Add('boot: ' + (Get-CleanText $_.Exception.Message 300))
    } finally {
        if ($null -ne $session) {
            $session.Socket.Dispose()
        }
        if ($null -ne $run.Console) {
            $run.Console.Dispose()
        }
        if ($null -ne $run.ConsoleLog) {
            $run.ConsoleLog.Dispose()
            $run.ConsoleLog = $null
        }
        if ($null -ne $proc) {
            $proc.Dispose()
        }
    }
    $text = Get-ConsoleText -Run $run
    $result.console_seen = $text.Length -gt 0
    $result.facts = Get-ConsoleFacts -Text $text
    $result.openvmm_log = Get-FileTail -Path $vmmLog -Lines 40
    $result.errors = $errs.ToArray()
    foreach ($e in $errs) {
        Write-Host "  $e"
    }
    return $result
}

# Test-CredentialAccess runs "cmdkey /list:<probe target>" in a process of
# Mode (plain, restricted or appcontainer), and tells whether the process
# sees the probe credential. The filter keeps the other credentials of the
# user out of the log. The header of the output also has the target name,
# so the script looks for the target line ("target=<name>"). Mode plain is
# the control: when the plain process does not see the probe, the results
# of the jails are not valid.
function Test-CredentialAccess {
    param([string]$Mode, [string]$Sid, [hashtable]$Ctx)
    $log = [System.IO.Path]::Combine($Ctx.RunDir, "cmdkey-$Mode.log")
    $cmdkey = [System.IO.Path]::Combine($env:SystemRoot, 'System32', 'cmdkey.exe')
    $out = [ordered]@{ mode = $Mode; ended = $false; exit_code = $null; sees_probe = $null; error = $null }
    try {
        $p = [SandpitSpike.Native]::Start($cmdkey, "cmdkey.exe /list:$ProbeTarget", $Ctx.RunDir, $log, $Mode, $Sid, 256MB, 1)
        try {
            $out.ended = $p.WaitForExit(15000)
            if ($out.ended) {
                $out.exit_code = $p.ExitCode
            }
        } finally {
            $p.Dispose()
        }
        # Remove NUL characters, in case cmdkey writes UTF-16.
        $text = (Read-TextFile -Path $log -Max 1MB).Replace([string][char]0, '')
        $out.sees_probe = $text.IndexOf("target=$ProbeTarget", [System.StringComparison]::OrdinalIgnoreCase) -ge 0
    } catch {
        $out.error = Get-CleanText $_.Exception.Message 300
    }
    return $out
}

# --- Checks -----------------------------------------------------------------

function New-Check {
    param([string]$Id, [string]$Title, [string]$Status, $Details, [string[]]$Notes = @())
    return [ordered]@{ id = $Id; title = $Title; status = $Status; details = $Details; notes = $Notes }
}

function Get-Report {
    param($Boot, [string]$Key)
    if ($null -eq $Boot -or $null -eq $Boot.facts) {
        return $null
    }
    if ($Boot.facts.report.Contains($Key)) {
        return $Boot.facts.report[$Key]
    }
    return $null
}

# Get-Disk0 finds the report line of the disk with the serial number.
function Get-Disk0 {
    param($Boot, [string]$Serial)
    if ($null -eq $Boot -or $null -eq $Boot.facts) {
        return $null
    }
    foreach ($d in $Boot.facts.disks) {
        if ($d -match '^(\S+) serial=(\S+) ro=(\S+)$' -and $Matches[2] -eq $Serial) {
            return [ordered]@{ name = $Matches[1]; serial = $Matches[2]; ro = $Matches[3] }
        }
    }
    return $null
}

function Get-BootStarted {
    param($Boot)
    return $null -ne $Boot -and ($Boot.hello -or ($null -ne $Boot.facts -and $Boot.facts.init_started))
}

function Get-SpikeChecks {
    param([hashtable]$Ctx, [hashtable]$Boots, $Cred)
    $a = if ($Boots.ContainsKey('a')) { $Boots['a'] } else { $null }
    $b = if ($Boots.ContainsKey('b')) { $Boots['b'] } else { $null }
    $list = [System.Collections.Generic.List[object]]::new()
    $results = @{}

    foreach ($id in $Ctx.Checks) {
        $check = $null
        if ($id -eq 'S1') {
            $cpus = Get-Report $a 'cpus'
            $kernelCpus = if ($null -ne $a) { $a.facts.kernel_cpus } else { $null }
            $started = Get-BootStarted $a
            $status = 'fail'
            if ($started -and ($cpus -eq [string]$Ctx.Cpus -or $kernelCpus -eq $Ctx.Cpus)) {
                $status = 'pass'
            } elseif ($started -and $null -eq $cpus -and $null -eq $kernelCpus) {
                $status = 'partial'
            }
            $check = New-Check 'S1' 'Direct boot with --single-process, --com1 none and the virtio console; all CPUs up' $status ([ordered]@{
                    cpus_wanted   = $Ctx.Cpus
                    cpus_init     = $cpus
                    cpus_kernel   = $kernelCpus
                    init_started  = $started
                    console_seen  = if ($null -ne $a) { $a.console_seen } else { $false }
                    kernel_panic  = if ($null -ne $a) { $a.facts.panic } else { $null }
                    exit_code     = if ($null -ne $a) { $a.exit_code } else { $null }
                    stop          = if ($null -ne $a) { $a.stop } else { $null }
                })
        } elseif ($id -eq 'S2') {
            $started = Get-BootStarted $a
            $initError = if ($null -ne $a) { $a.facts.init_error } else { $null }
            $status = if ($started -and $null -eq $initError) { 'pass' } else { 'fail' }
            $check = New-Check 'S2' 'Root file system on a read-only virtio-fs share; exec bit of /bin/sandpit-init' $status ([ordered]@{
                    init_started = $started
                    init_run     = if ($null -ne $a) { $a.facts.init_run } else { $null }
                    init_error   = $initError
                    root_error   = if ($null -ne $a) { $a.facts.root_error } else { $null }
                    init_mode    = Get-Report $a 'init-mode'
                })
        } elseif ($id -eq 'S3') {
            $ok = $null -ne $a -and $a.hello -and $a.protocol -eq 1 -and $a.agent -eq $InitAgent
            $status = if ($ok) { 'pass' } else { 'fail' }
            $check = New-Check 'S3' "Hybrid vsock CONNECT $VsockPort to the guest agent; the hello answers" $status ([ordered]@{
                    hello            = if ($null -ne $a) { $a.hello } else { $false }
                    agent            = if ($null -ne $a) { $a.agent } else { $null }
                    protocol         = if ($null -ne $a) { $a.protocol } else { $null }
                    ok_line          = if ($null -ne $a) { $a.hybrid_reply } else { $null }
                    connect_attempts = if ($null -ne $a) { $a.connect_attempts } else { 0 }
                })
        } elseif ($id -eq 'S4') {
            $ping = if ($null -ne $a) { $a.ping } else { $null }
            $upload = if ($null -ne $a) { $a.upload } else { $null }
            $status = 'error'
            if ($null -ne $ping -and $null -ne $upload) {
                $status = if ($upload.mbit_s -ge $TargetMbit -and $ping.p50_ms -lt $TargetRttMs) { 'partial' } else { 'fail' }
            }
            $check = New-Check 'S4' 'Ethernet frames over vsock: throughput and round trip time' $status ([ordered]@{
                    target_mbit_s = $TargetMbit
                    target_p50_ms = $TargetRttMs
                    yamux_ping    = $ping
                    upload        = $upload
                }) @('The script measures the vsock path only. The TAP bridge in the guest and the network stack of the helper add more cost.',
                'Status partial: the vsock path meets the targets. Repeat the check with iperf3 when the network over vsock works.')
        } elseif ($id -eq 'S5') {
            $base = Get-Disk0 $a $SerialBase
            $rw = Get-Disk0 $a $SerialRW
            $ok = $null -ne $base -and $base.ro -eq '1' -and $null -ne $rw -and $rw.ro -eq '0'
            $status = if ($ok) { 'pass' } else { 'fail' }
            $check = New-Check 'S5' 'Two virtio-blk disks (sparse raw files) with serial numbers, one read-only' $status ([ordered]@{
                    base  = $base
                    rw    = $rw
                    disks = if ($null -ne $a) { $a.facts.disks } else { @() }
                })
        } elseif ($id -eq 'S6') {
            $smokePath = [System.IO.Path]::Combine($Ctx.ShareDir, 'smoke')
            $smoke = (Read-TextFile -Path $smokePath -Max 4096) -eq "$InitAgent`n"
            $execAfter = Get-Report $a 'exec-after'
            $execKept = Get-Report $b 'exec-before'
            $walk = Get-Report $a 'walk'
            $walkFiles = $null
            if ($null -ne $walk -and $walk -match 'files=(\d+)') {
                $walkFiles = [int]$Matches[1]
            }
            $status = 'fail'
            if ($smoke -and $execAfter -eq '0755' -and $execKept -eq '0755' -and ($Ctx.TreeFiles -eq 0 -or $walkFiles -eq $Ctx.TreeFiles)) {
                $status = 'pass'
            } elseif ($smoke) {
                $status = 'partial'
            }
            $check = New-Check 'S6' 'Workspace share: write, chmod +x that stays, case, rename over an open file, walk of a large tree' $status ([ordered]@{
                    write_seen_on_host = $smoke
                    exec_after_chmod   = $execAfter
                    exec_after_restart = $execKept
                    case               = Get-Report $a 'case'
                    rename_open        = Get-Report $a 'rename-open'
                    tree_files         = $Ctx.TreeFiles
                    walk               = $walk
                    walk_second_boot   = Get-Report $b 'walk'
                }) @('The walk does an lstat of each file, as git status does. Run git status in a real repository when the openvmm backend works.')
        } elseif ($id -eq 'S7') {
            $r = if ($Boots.ContainsKey('jail-r')) { $Boots['jail-r'] } else { $null }
            $ac = if ($Boots.ContainsKey('jail-ac')) { $Boots['jail-ac'] } else { $null }
            $status = if ($null -ne $r -and $r.hello) { 'pass' } else { 'fail' }
            $check = New-Check 'S7' 'Jail: (a) restricted token and job object, (b) AppContainer with no capabilities' $status ([ordered]@{
                    restricted_boots       = if ($null -ne $r) { $r.hello } else { $false }
                    restricted_errors      = if ($null -ne $r) { $r.errors } else { @() }
                    appcontainer_sid       = $Ctx.AppContainerSid
                    appcontainer_boots     = if ($null -ne $ac) { $ac.hello } else { $false }
                    appcontainer_errors    = if ($null -ne $ac) { $ac.errors } else { @() }
                    probe_added            = if ($null -ne $Cred) { $Cred['probe_added'] } else { $null }
                    credentials_plain      = if ($null -ne $Cred) { $Cred['plain'] } else { $null }
                    credentials_restricted = if ($null -ne $Cred) { $Cred['restricted'] } else { $null }
                    credentials_container  = if ($null -ne $Cred) { $Cred['appcontainer'] } else { $null }
                    credentials_error      = if ($null -ne $Cred) { $Cred['error'] } else { $null }
                }) @('(a) must pass. When (b) boots and cannot see the probe credential, microvm.windows_appcontainer can be turned on.',
                'The credential results are valid only when credentials_plain.sees_probe is true.')
        } elseif ($id -eq 'S8') {
            $check = New-Check 'S8' 'dockerd in the guest (cgroup v2, netfilter)' 'manual' ([ordered]@{}) @('The test init has no Docker Engine. Do this check by hand when the openvmm backend works (see docs/design/windows-spike.md).')
        } elseif ($id -eq 'S9') {
            if ($Ctx.Arch -eq 'Arm64') {
                $parts = @('S1', 'S2', 'S3', 'S5') | ForEach-Object { $results[$_] }
                $status = if (@($parts | Where-Object { $_ -ne 'pass' }).Count -eq 0) { 'pass' } else { 'fail' }
                $check = New-Check 'S9' 'S1 to S5 on Windows 11 Arm64 with Image' $status ([ordered]@{
                        device_tree = $Ctx.DeviceTree
                        s1_to_s5    = $parts
                        s4          = $results['S4']
                    }) @('Select S1, S2, S3 and S5 together with S9.')
            } else {
                $check = New-Check 'S9' 'S1 to S5 on Windows 11 Arm64 with Image' 'skipped' ([ordered]@{ arch = $Ctx.Arch }) @('Run the script on a Windows 11 Arm64 host.')
            }
        } elseif ($id -eq 'S10') {
            $ok = $null -ne $a -and $a.hello -and $null -ne $a.memory
            $status = if ($ok) { 'pass' } else { 'error' }
            $check = New-Check 'S10' 'Start time and host memory of one VM' $status ([ordered]@{
                    hello_ms_first  = if ($null -ne $a) { $a.hello_ms } else { $null }
                    hello_ms_second = if ($null -ne $b) { $b.hello_ms } else { $null }
                    memory          = if ($null -ne $a) { $a.memory } else { $null }
                    memory_mib_vm   = $Ctx.MemoryMiB
                }) @('The start time is from the start of openvmm.exe to the hello answer. It includes the polling of the script (100 ms).')
        }
        $results[$id] = $check.status
        $list.Add($check)
    }
    return , $list.ToArray()
}

# --- Main -------------------------------------------------------------------

if (-not $IsWindows) {
    throw 'This script runs only on Windows.'
}

$startedAt = (Get-Date).ToString('o')
$selected = [System.Collections.Generic.List[string]]::new()
foreach ($c in @('S1', 'S2', 'S3', 'S4', 'S5', 'S6', 'S7', 'S8', 'S9', 'S10')) {
    if ($Checks -contains $c) {
        $selected.Add($c)
    }
}

$kernelPath = (Resolve-Path -LiteralPath $Kernel).ProviderPath
$vmm = Get-Command -Name $OpenVMM -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
if ($null -eq $vmm) {
    throw "Cannot find openvmm.exe ($OpenVMM). Give its path with -OpenVMM."
}
$openvmmPath = $vmm.Source
$arch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()
if ($arch -ne 'X64' -and $arch -ne 'Arm64') {
    throw "The host architecture $arch is not supported. Use an x64 or Arm64 host."
}
$goArch = if ($arch -eq 'X64') { 'amd64' } else { 'arm64' }

# The x64 kernel must be an uncompressed ELF file (vmlinux). The Arm64
# kernel is an Image with the magic "ARM\x64" at offset 56.
$head = [byte[]]::new(64)
$fs = [System.IO.File]::OpenRead($kernelPath)
try {
    $got = $fs.Read($head, 0, 64)
} finally {
    $fs.Dispose()
}
if ($arch -eq 'X64' -and ($got -lt 4 -or $head[0] -ne 0x7F -or $head[1] -ne 0x45 -or $head[2] -ne 0x4C -or $head[3] -ne 0x46)) {
    throw "$kernelPath is not an ELF file. On x64, give the uncompressed kernel vmlinux."
}
if ($arch -eq 'Arm64' -and ($got -lt 60 -or $head[56] -ne 0x41 -or $head[57] -ne 0x52 -or $head[58] -ne 0x4D -or $head[59] -ne 0x64)) {
    throw "$kernelPath is not an arm64 Image. On Arm64, give the kernel Image."
}

if ($OutDir -eq '') {
    $OutDir = [System.IO.Path]::Combine($env:LOCALAPPDATA, 'sandpit-spike')
}
$outPath = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($OutDir)
$runDir = [System.IO.Path]::Combine($outPath, (Get-Date).ToString('yyyyMMdd-HHmmss'))
if ($runDir.Contains(',')) {
    throw "The output folder $runDir has a comma. OpenVMM cannot take a path with a comma. Give another -OutDir."
}
[void][System.IO.Directory]::CreateDirectory($runDir)
Write-Host "Results go to $runDir"

if (-not ('SandpitSpike.Native' -as [type])) {
    Add-Type -TypeDefinition $NativeSource -Language CSharp -IgnoreWarnings
}

# More OpenVMM log lines help to find the cause of a failure.
if ([string]::IsNullOrEmpty($env:OPENVMM_LOG)) {
    $env:OPENVMM_LOG = 'info'
}

# The test init.
$initBuilt = $false
if ($Init -ne '') {
    $initPath = (Resolve-Path -LiteralPath $Init).ProviderPath
} else {
    $repo = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
    $go = Get-Command -Name go -CommandType Application -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($null -eq $go) {
        throw 'Go is not installed. Install Go, or give a static Linux build of internal/vmm/testdata/smokeinit with -Init.'
    }
    $initPath = [System.IO.Path]::Combine($runDir, 'sandpit-init')
    $saved = @{ GOOS = $env:GOOS; GOARCH = $env:GOARCH; CGO_ENABLED = $env:CGO_ENABLED }
    Push-Location -LiteralPath $repo
    try {
        $env:GOOS = 'linux'
        $env:GOARCH = $goArch
        $env:CGO_ENABLED = '0'
        Write-Host "Build the test init for linux/$goArch ..."
        & $go.Source build -trimpath -o $initPath ./internal/vmm/testdata/smokeinit
        if ($LASTEXITCODE -ne 0) {
            throw "go build of the test init failed with exit code $LASTEXITCODE"
        }
    } finally {
        Pop-Location
        foreach ($k in @($saved.Keys)) {
            if ($null -eq $saved[$k]) {
                Remove-Item -LiteralPath "Env:$k" -ErrorAction SilentlyContinue
            } else {
                Set-Item -LiteralPath "Env:$k" -Value $saved[$k]
            }
        }
    }
    $initBuilt = $true
}

# The version of openvmm.exe.
$versionLog = [System.IO.Path]::Combine($runDir, 'openvmm-version.txt')
$openvmmVersion = $null
try {
    $vp = [SandpitSpike.Native]::Start($openvmmPath, 'openvmm.exe --version', $runDir, $versionLog, 'plain', '', 0, 0)
    try {
        if ($vp.WaitForExit(15000)) {
            $openvmmVersion = Get-CleanText ((Read-TextFile -Path $versionLog -Max 4096) -split "`r?`n" | Select-Object -First 1) 100
        }
    } finally {
        $vp.Dispose()
    }
} catch {
    $openvmmVersion = 'error: ' + (Get-CleanText $_.Exception.Message 200)
}

$cv = Get-ItemProperty -Path 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion' -ErrorAction SilentlyContinue
$cpu = Get-CimInstance -ClassName Win32_Processor -ErrorAction SilentlyContinue | Select-Object -First 1
$computer = Get-CimInstance -ClassName Win32_ComputerSystem -ErrorAction SilentlyContinue
$identity = [System.Security.Principal.WindowsIdentity]::GetCurrent()
$hostFacts = [ordered]@{
    product         = Get-Member0 $cv 'ProductName'
    display_version = Get-Member0 $cv 'DisplayVersion'
    edition         = Get-Member0 $cv 'EditionID'
    build           = "$(Get-Member0 $cv 'CurrentBuild').$(Get-Member0 $cv 'UBR')"
    arch            = $arch
    cpu             = Get-Member0 $cpu 'Name'
    logical_cpus    = [Environment]::ProcessorCount
    memory_mib      = if ($null -ne $computer) { [long]((Get-Member0 $computer 'TotalPhysicalMemory') / 1MB) } else { $null }
    whp             = [SandpitSpike.Native]::WhpStatus()
    administrator   = ([System.Security.Principal.WindowsPrincipal]$identity).IsInRole([System.Security.Principal.WindowsBuiltInRole]::Administrator)
    powershell      = $PSVersionTable.PSVersion.ToString()
}
Write-Host "Host: build $($hostFacts.build), $arch, WHP $($hostFacts.whp)"

$ctx = @{
    Checks          = $selected.ToArray()
    RunDir          = $runDir
    OpenVMM         = $openvmmPath
    Kernel          = $kernelPath
    InitPath        = $initPath
    ShareDir        = [System.IO.Path]::Combine($runDir, 'share')
    Cpus            = $Cpus
    MemoryMiB       = $MemoryMiB
    BootTimeout     = $BootTimeoutSeconds
    ReportTimeout   = [Math]::Max(60, [int]($TreeFiles / 250))
    TreeFiles       = $TreeFiles
    UploadMiB       = $UploadMiB
    ConsoleMode     = if ($ConsoleFile) { 'file' } else { 'listen' }
    DeviceTree      = $arch -eq 'Arm64' -and -not $Acpi
    Arch            = $arch
    AppContainerSid = $null
}
[void][System.IO.Directory]::CreateDirectory($ctx.ShareDir)

$needA = @($selected | Where-Object { $_ -in @('S1', 'S2', 'S3', 'S4', 'S5', 'S6', 'S9', 'S10') }).Count -gt 0
$needB = ($selected -contains 'S6') -or ($selected -contains 'S10')
$needJail = $selected -contains 'S7'
$treeFilesMade = 0
if ($selected -contains 'S6' -and $TreeFiles -gt 0) {
    Write-Host "Make a tree of $TreeFiles files for S6 ..."
    $treeTime = [System.Diagnostics.Stopwatch]::StartNew()
    New-FileTree -Root ([System.IO.Path]::Combine($ctx.ShareDir, 'tree')) -Files $TreeFiles
    $treeFilesMade = $TreeFiles
    Write-Host "  done in $([long]$treeTime.Elapsed.TotalSeconds) s"
}
$ctx.TreeFiles = $treeFilesMade

$boots = @{}
$cred = $null
if ($needA) {
    $boots['a'] = Invoke-SpikeBoot -Name 'a' -Mode 'plain' -Ctx $ctx -Measure:($selected -contains 'S4')
}
if ($needB) {
    $boots['b'] = Invoke-SpikeBoot -Name 'b' -Mode 'plain' -Ctx $ctx
}
if ($needJail) {
    $boots['jail-r'] = Invoke-SpikeBoot -Name 'jail-r' -Mode 'restricted' -Ctx $ctx
    $containerName = 'Sandpit.Spike'
    $grants = [System.Collections.Generic.List[string]]::new()
    $probePass = [System.Guid]::NewGuid().ToString('N')
    $probeAdded = $false
    try {
        # A throwaway credential. It shows whether a jailed process can read
        # the Credential Manager of the user. It is not a real secret.
        $null = & cmdkey.exe "/generic:$ProbeTarget" '/user:sandpit-spike' "/pass:$probePass" 2>&1
        $probeAdded = $LASTEXITCODE -eq 0
        $ctx.AppContainerSid = [SandpitSpike.Native]::AppContainerSid($containerName)
        $sid = $ctx.AppContainerSid
        # The AppContainer needs access to the files of the VM.
        foreach ($g in @(
                @($runDir, '(OI)(CI)(F)'),
                @($kernelPath, '(RX)'),
                @($openvmmPath, '(RX)'),
                @((Split-Path -Parent $openvmmPath), '(OI)(CI)(RX)'))) {
            $null = & icacls.exe $g[0] /grant "*${sid}:$($g[1])" 2>&1
            if ($LASTEXITCODE -eq 0) {
                $grants.Add($g[0])
            } else {
                Write-Host "  cannot give the AppContainer access to $($g[0]) (icacls exit code $LASTEXITCODE)"
            }
        }
        $boots['jail-ac'] = Invoke-SpikeBoot -Name 'jail-ac' -Mode 'appcontainer' -Ctx $ctx -AppContainerSid $sid
        $cred = @{
            probe_added  = $probeAdded
            plain        = Test-CredentialAccess -Mode 'plain' -Sid '' -Ctx $ctx
            restricted   = Test-CredentialAccess -Mode 'restricted' -Sid '' -Ctx $ctx
            appcontainer = Test-CredentialAccess -Mode 'appcontainer' -Sid $sid -Ctx $ctx
        }
    } catch {
        Write-Host ('  S7: ' + (Get-CleanText $_.Exception.Message 300))
        if ($null -eq $cred) {
            $cred = @{ error = Get-CleanText $_.Exception.Message 300 }
        }
    } finally {
        if ($null -ne $ctx.AppContainerSid) {
            foreach ($path in $grants) {
                $null = & icacls.exe $path /remove "*$($ctx.AppContainerSid)" 2>&1
            }
            [SandpitSpike.Native]::DeleteAppContainer($containerName)
        }
        $null = & cmdkey.exe "/delete:$ProbeTarget" 2>&1
    }
}

$checkList = Get-SpikeChecks -Ctx $ctx -Boots $boots -Cred $cred

$doc = [ordered]@{
    schema      = 1
    tool        = 'scripts/windows/spike.ps1'
    started_at  = $startedAt
    finished_at = (Get-Date).ToString('o')
    host        = $hostFacts
    inputs      = [ordered]@{
        openvmm         = [ordered]@{ path = $openvmmPath; version = $openvmmVersion; sha256 = (Get-FileHash -LiteralPath $openvmmPath -Algorithm SHA256).Hash.ToLowerInvariant() }
        kernel          = [ordered]@{ path = $kernelPath; sha256 = (Get-FileHash -LiteralPath $kernelPath -Algorithm SHA256).Hash.ToLowerInvariant() }
        init            = [ordered]@{ path = $initPath; built = $initBuilt; sha256 = (Get-FileHash -LiteralPath $initPath -Algorithm SHA256).Hash.ToLowerInvariant() }
        cpus            = $Cpus
        memory_mib      = $MemoryMiB
        console         = $ctx.ConsoleMode
        device_tree     = $ctx.DeviceTree
        tree_files      = $ctx.TreeFiles
        upload_mib      = $UploadMiB
        openvmm_log_env = $env:OPENVMM_LOG
    }
    checks      = $checkList
    boots       = $boots
}
$jsonPath = [System.IO.Path]::Combine($runDir, 'spike.json')
[System.IO.File]::WriteAllText($jsonPath, ($doc | ConvertTo-Json -Depth 12), [System.Text.UTF8Encoding]::new($false))

Write-Host ''
$failed = $false
foreach ($c in $checkList) {
    Write-Host ('{0,-4} {1,-8} {2}' -f $c.id, $c.status, $c.title)
    if ($c.status -eq 'fail' -or $c.status -eq 'error') {
        $failed = $true
    }
}
Write-Host ''
Write-Host "Wrote $jsonPath"
Write-Host 'Copy the results into docs/design/windows-spike.md.'
if ($failed) {
    exit 1
}
exit 0
