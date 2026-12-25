# Sandpit benchmark

This document is for contributors. It tells what the benchmarks measure,
how they measure it, how to run them and how to compare two results. It
also records the results. The benchmarks give the numbers for the
decisions that depend on speed and memory, for example the choice between
libkrun and Virtualization.framework on macOS.

## What the benchmarks measure

The benchmarks are in `test/e2e/bench_test.go`. They have the build tags
`e2e` and `bench`, and they use the end-to-end harness. Each benchmark
measures one backend: the backend of `SANDPIT_E2E_BACKEND`.

| Benchmark | What it measures | Units |
| --- | --- | --- |
| `BenchmarkStart/create` | `sandpit create` of a new sandbox (which also starts it), until the end of the first `sandpit exec` of `true` | ns/op |
| `BenchmarkStart/cold` | `sandpit start` of a sandbox that never ran, until the end of the first exec of `true` | ns/op |
| `BenchmarkStart/warm` | `sandpit start` of a stopped sandbox that ran before, until the end of the first exec of `true` | ns/op |
| `BenchmarkStart/base` | The same as `BenchmarkStart/create`, with the base template that users get (`ghcr.io/itbm-labs/sandpit/base:1`). The pull of the template is not in the time. | ns/op |
| `BenchmarkStop/stop` | `sandpit stop` of a running sandbox. The workspace is a Git repository, so the Git guard has work. | ns/op |
| `BenchmarkStop/rm` | `sandpit rm -f` of a running sandbox | ns/op |
| `BenchmarkStop/rmStopped` | `sandpit rm -f` of a stopped sandbox | ns/op |
| `BenchmarkExec` | One `sandpit exec` of `true` in a running sandbox, from the start of the CLI to its end | ns/op |
| `BenchmarkOutput/pipe` | `sandpit exec` of `seq 1 500000`, with no terminal | ns/op, lines/s |
| `BenchmarkOutput/tty` | `sandpit exec -it` of `seq 1 5000`, in a terminal | ns/op, lines/s |
| `BenchmarkFiles/<location>/<operation>` | One file operation of `fsbench` (see below) | ns/op, and MB/s or files/s |
| `BenchmarkVisibility` | From a write of a new file in the workspace on the host, to the first `lstat` in the guest that finds the file | ns/op |
| `BenchmarkReplay` | From a write of a new file in the workspace on the host, to the first inotify event of the file in the guest | ns/op |
| `BenchmarkConnections` | 500 new TCP connections from the guest to a server on the host, 20 at the same time. The server closes each connection first. | ns/op (all connections), p50-ms, p99-ms and max-ms (one connection) |
| `BenchmarkTransfer/download`, `/upload` | One HTTP transfer of 128 MiB between the guest and a server on the host | ns/op, MB/s |
| `BenchmarkTransfer/downloadTLS` | The same download with HTTPS, which the gateway sends on as it is | ns/op, MB/s |
| `BenchmarkTransfer/downloadIntercepted` | The same download with HTTPS, which the gateway decrypts because the host has an HTTP rule | ns/op, MB/s |
| `BenchmarkImport/base` | `sandpit template pull` of an image in a file: 64 MiB of large files and 10,000 small files | ns/op |
| `BenchmarkImport/derived` | The same for an image that adds a layer of 100 small files to an image that the daemon has | ns/op |
| `BenchmarkMemory/idle` | Memory of a new sandbox that runs only its agent session | host-MiB, guest-avail-MiB |
| `BenchmarkMemory/afterFiles` | Memory of a sandbox after `fsbench` wrote a file of 256 MiB and a tree of 20,000 files on its disk. The files stay. | host-MiB, guest-avail-MiB |
| `BenchmarkMemory/docker` | Memory of a sandbox of the Docker template, with one container that sleeps | host-MiB, guest-avail-MiB |

The locations of `BenchmarkFiles` are:

- `host`: a folder of the host, on the file system of the workspace. This
  is the baseline. `fsbench` runs on the host.
- `workspace`: the workspace of the sandbox, which is a folder of the host.
- `disk`: `/var/tmp` in the sandbox, on the disk of the sandbox.
- `tmp`: `/tmp` in the sandbox.

The operations of `BenchmarkFiles` are:

| Operation | What `fsbench` does in the timed part | Extra unit |
| --- | --- | --- |
| `seqwrite256M_fsync` | Writes a file of 256 MiB in blocks of 1 MiB, then calls `fsync` and closes the file | MB/s |
| `seqread` | Reads the file of `seqwrite`. Before the timed part, `fsbench` writes the file, calls `fsync` and asks the kernel to drop the file from its page cache. | MB/s |
| `untar20k` | Extracts a tar archive of 20,000 small files from memory | files/s |
| `walk` | Lists all folders of the extracted tree, and gets the attributes (`lstat`) of each entry | files/s |
| `rm` | Removes the extracted tree | files/s |

`host-MiB` is `memory_usage_bytes` of the API: the memory that the sandbox
uses on the host (see [Memory measurement](#memory-measurement)).
`guest-avail-MiB` is `MemAvailable` of `/proc/meminfo` in the guest. The
memory benchmarks do not report ns/op.

## Method

- **Harness.** The benchmarks use one daemon of the end-to-end harness
  (`Shared`), the `sandpit` CLI and real sandboxes. The template is the
  template of the end-to-end tests (`SANDPIT_E2E_TEMPLATE`, by default
  `alpine:3.22`). `bench.yml` pins it by digest. `BenchmarkMemory/docker`
  uses the Docker template of the end-to-end tests, which is pinned by
  digest.
- **Resources.** Each sandbox has 2 CPUs and 2 GiB of memory
  (`--cpus 2 --memory 2GiB`).
- **Workload.** `test/e2e/testdata/fsbench` is a small static Go program.
  The harness copies it into the sandbox with `sandpit cp`, and runs it with
  `sandpit exec`. `fsbench` measures the time of each operation itself, so
  the time of `sandpit exec` is not in the result of `BenchmarkFiles`. The
  data comes from a random generator with the fixed seed `20261128`. Each
  run thus writes the same bytes and the same tree: 100 files in each
  folder, and each file 0 to 4,095 bytes.
- **Network.** `test/e2e/testdata/netbench` is a small static Go program,
  which measures in the guest as `fsbench` does. All servers run in the test
  process, so no outside server is in the results. `BenchmarkConnections`
  and the plain transfers go to `host.sandpit.internal`. The HTTPS
  transfers go to the fake internet of the end-to-end tests, through its
  upstream proxy. `max-ms` is the longest time of one connection in all
  iterations. gVisor takes the source ports at random, so 500 connections
  use some ports again. A connection that must wait for its port shows
  here.
- **Import.** Each iteration of `BenchmarkImport` makes an image with new
  random data, so the daemon cannot use the layers of an earlier iteration.
  The time to make the image is not in ns/op.
- **Timed part.** Each benchmark reports only the part that it names as
  ns/op. The other parts of an iteration are not in ns/op, for example the
  removal of a sandbox after `BenchmarkStart/create`, or the extraction of
  the tree before `walk`.
- **Latency.** `BenchmarkVisibility` and `BenchmarkReplay` run
  `fsbench stat-server` or `fsbench inotify-server` in the guest, with
  `sandpit exec -i`. The guest server writes a line when it is ready. The
  host then writes the file and waits for the next line of the server. The
  `stat-server` calls `lstat` each millisecond. Thus ns/op also has the time
  of one line from the guest to the host.
- **Warm-up.** Each benchmark does one warm-up run in each test run. The
  results do not count it.
- **Samples.** Each benchmark uses `b.Loop`, with the default
  `-benchtime` of 1 second. `-count 10` gives 10 samples of each benchmark.
- **Memory.** `BenchmarkMemory` prepares the sandbox, and then waits
  5 seconds. It then reads `memory_usage_bytes` and `MemAvailable` again and
  again for 1 second, and reports the means. The log of the benchmark tells
  how the helper measures the memory.
- **Environment.** Before the first result, the benchmarks write
  configuration lines: `sandpit-backend`, `sandpit-root`, `sandpit-cpus`,
  `sandpit-kernel`, `sandpit-runsc` (gVisor only), `sandpit-version` and
  `sandpit-template` (the reference and the digest). The go command adds
  `goos`, `goarch`, `pkg` and `cpu`. `benchstat` shows these lines with the
  results.

## Memory measurement

The daemon gives `memory_usage_bytes` in `GET /v1/sandboxes/{id}` and in
`sandpit --format json inspect` while the sandbox runs. The list of
sandboxes does not have the value, because the daemon would have to ask
each helper. For a stopped sandbox, or when the daemon cannot measure, the
value is not set.

The daemon asks the helper of the sandbox (`OpStats` of `helperproto`) on
the control session that the helper already has. It waits at most
2 seconds, at the same time as it asks the guest agent for the agent
session. A slow helper thus does not make `GET` slow. The daemon accepts a
value only when the source is `cgroup`, `pss` or `rss`, and the value is
more than 0 and not more than 2^50 bytes.

The gVisor helper uses one of these sources:

1. **`cgroup`.** The memory counter of the cgroup of the sandbox:
   `memory.current` on cgroup v2, or `memory.usage_in_bytes` of the memory
   controller on cgroup v1. The kernel charges to the cgroup all the memory
   of its processes: the guest memory of the gVisor Sentry, the page cache
   that they use, and the kernel memory for them. The helper uses only a
   cgroup that belongs to this sandbox alone. With root, runsc puts the
   sandbox in the cgroup `/sandpit/<sandbox ID>`. Without root, the helper
   can be in the systemd scope `sandpit-<sandbox ID>-<PID>.scope`.
2. **`pss`.** When there is no such cgroup, the helper adds the
   proportional set sizes (PSS) of the runsc sandbox and gofer processes,
   from `/proc/<PID>/smaps_rollup`. This value is lower than the cgroup
   counter. It does not count the kernel memory and the page cache that the
   cgroup counter counts, guest memory that only the stub processes of the
   guest map, or the memory of the other runsc processes and of the helper.

The helper opens these files before it applies its jail, and keeps them
open. The helper log (`vmm.log`) has one line that tells the source and
the cgroup or the processes, for example:

```text
level=INFO msg="memory measurement" sandbox=0f3a73fde578 source=cgroup of=/sandpit/0f3a73fde578
```

The libkrun helper gives the resident set size (`VmRSS`) of its own process,
with the source `rss`. The guest memory of the virtual machine is in this
process.

The value of all sources includes the page cache of the guest, because the
guest keeps its page cache in its own memory. Thus
`BenchmarkMemory/afterFiles` is much larger than `BenchmarkMemory/idle`.

## Run the benchmarks

The benchmarks need the same tools and variables as the end-to-end tests.
See [Benchmarks](../dev/testing.md#benchmarks).

1. Set the variables of the end-to-end tests, for example
   `SANDPIT_E2E_RUNSC`.
2. Run the benchmarks:

   ```console
   $ make bench BENCH_BACKEND=gvisor BENCH_COUNT=10
   ```

3. Read the result in `bench/<backend>-<host>.txt`.

`BENCH_PATTERN` selects some benchmarks only, for example
`BENCH_PATTERN=BenchmarkMemory`. Run the benchmarks as root to get the
`cgroup` memory source on gVisor. A full run with `-count 10` takes about
50 minutes in the development container.

To pin the template, give a reference with the digest of the image for the
platform of the host:

```console
$ SANDPIT_E2E_TEMPLATE=alpine:3.22@sha256:9db2934886712d877c932e07249c75a59e6ca27adfbccc05261987a17bef2d63 make bench
```

Sandpit does not pull a template by the digest of an image index (a
multi-platform image). Use the digest of the image of one platform.

## Compare two results

Use `benchstat` from `golang.org/x/perf`.

To compare two runs of one backend, for example before and after a change:

```console
$ benchstat old.txt new.txt
```

To compare two backends, put the backends in the columns. Each file has
other configuration lines (for example `sandpit-backend` and
`sandpit-kernel`), so tell `benchstat` to put all results in one table:

```console
$ benchstat -table "" -col sandpit-backend gvisor-github.txt libkrun-github.txt
```

## Hard limits

A small change of the speed does not show in one run on a shared runner. A
change of the order of magnitude does. `test/benchlimits` compares the
results with hard limits, which are far above the results of a normal run.
It uses the median of the samples, and the largest sample for `max-ms` and
`Start/base`. A
benchmark with a limit and no result fails too.

```console
$ make bench BENCH_BACKEND=gvisor
$ make bench-check BENCH_BACKEND=gvisor
```

| Benchmark | Limit |
| --- | --- |
| `Start/create`, `Start/cold`, `Start/warm` | 5 s |
| `Start/base` | 15 s for the largest sample |
| `Stop/stop`, `Stop/rm`, `Stop/rmStopped` | 3 s |
| `Exec` | 0.5 s |
| `Output/pipe`, `Output/tty` | 30 s |
| `Connections` | 5 s for the longest connection (`max-ms`), 0.5 s for the median connection (`p50-ms`) |
| `Transfer/*` | 20 s |
| `Import/base`, `Import/derived` | 60 s |
| `Visibility`, `Replay` | 1 s |

The file and memory benchmarks have no limit, because their results depend
on the disk and the kernel of the host. When you change a limit, change
`limits` in `test/benchlimits/main.go` and this table.

## Weekly runs in CI

`.github/workflows/bench.yml` runs the benchmarks with `-count 10` once a
week, and when a maintainer starts it. It does not run for pull requests,
so it never blocks a merge. After the benchmarks, each job runs
`make bench-check`, so a result over a hard limit fails the job.

- The workflow pins the template by the digest of the linux/amd64 image of
  `alpine:3.22`. Change the digest by hand.
- The `gvisor` job runs the benchmarks as root on `ubuntu-26.04`.
- The `guest` job builds the guest artefacts (`guest.yml`), or gets them
  from the cache.
- The `libkrun` job installs the guest artefacts in `/usr/lib/sandpit`, and
  runs the benchmarks as root on `ubuntu-26.04` with `/dev/kvm`. The
  backend is new, so a failure of this job does not fail the run.

Each job uploads the `bench` folder as an artefact: `bench-gvisor` and
`bench-libkrun`. The job summary also shows the result. The hardware of a
hosted runner is shared, so the numbers change from run to run. Compare the
two backends of one run, or many runs.

## Results

### gVisor in the development container (container run)

This is a container run, not a run on a real host. The development
container of the project is a virtual machine, so the numbers include the
cost of that virtualisation. Use them as a baseline for later runs in the
same container. Do not compare them with the numbers of other hosts.

| Item | Value |
| --- | --- |
| Date | 2026-11-28 |
| Command | `make bench BENCH_BACKEND=gvisor BENCH_COUNT=10`, as root (the full `-count 10`, 47 minutes) |
| CPU and memory | 4 CPUs (Intel Xeon at 2.10 GHz), 15 GiB |
| Kernel | Linux 6.18.44, cgroup v1 memory controller |
| File system | ext4 on a virtual disk, for the host folder and the workspace |
| runsc | release-20261116.0 |
| Sandpit | the development build of the change that added the benchmarks |
| Template | `alpine:3.22`, image `sha256:9db2934886712d877c932e07249c75a59e6ca27adfbccc05261987a17bef2d63` |
| Memory source | `cgroup` (`/sandpit/<sandbox ID>`) |

`benchstat` gives the median and the 95% confidence interval of the 10
samples of each benchmark:

```text
                                     │ bench/gvisor-container.txt │
                                     │           sec/op           │
Start/create-4                                       275.6m ±  1%
Start/cold-4                                         165.1m ± 72%
Start/warm-4                                         218.3m ± 28%
Exec-4                                               16.33m ±  5%
Files/host/seqwrite256M_fsync-4                      301.5m ±  4%
Files/host/seqread-4                                 99.27m ±  4%
Files/host/untar20k-4                                 6.674 ± 35%
Files/host/walk-4                                    44.43m ± 25%
Files/host/rm-4                                      166.2m ± 10%
Files/workspace/seqwrite256M_fsync-4                 321.1m ± 10%
Files/workspace/seqread-4                            54.14m ±  6%
Files/workspace/untar20k-4                            20.87 ±  5%
Files/workspace/walk-4                               465.7m ± 24%
Files/workspace/rm-4                                  1.187 ± 11%
Files/disk/seqwrite256M_fsync-4                      312.3m ±  3%
Files/disk/seqread-4                                 53.50m ± 15%
Files/disk/untar20k-4                                 11.07 ± 14%
Files/disk/walk-4                                    402.8m ± 13%
Files/disk/rm-4                                      518.6m ±  8%
Files/tmp/seqwrite256M_fsync-4                       317.0m ±  4%
Files/tmp/seqread-4                                  54.92m ±  9%
Files/tmp/untar20k-4                                  10.89 ±  8%
Files/tmp/walk-4                                     381.9m ± 23%
Files/tmp/rm-4                                       565.6m ± 18%
Visibility-4                                         2.119m ±  3%
Replay-4                                             53.96m ±  1%
geomean                                              287.9m

                                     │ bench/gvisor-container.txt │
                                     │            B/s             │
Files/host/seqwrite256M_fsync-4                     849.0Mi ±  4%
Files/host/seqread-4                                2.519Gi ±  4%
Files/workspace/seqwrite256M_fsync-4                797.4Mi ± 11%
Files/workspace/seqread-4                           4.618Gi ±  6%
Files/disk/seqwrite256M_fsync-4                     819.8Mi ±  3%
Files/disk/seqread-4                                4.674Gi ± 13%
Files/tmp/seqwrite256M_fsync-4                      807.6Mi ±  4%
Files/tmp/seqread-4                                 4.553Gi ±  8%
geomean                                             1.780Gi

                           │ bench/gvisor-container.txt │
                           │          files/s           │
Files/host/untar20k-4                      2.997k ± 55%
Files/host/walk-4                          453.3k ± 20%
Files/host/rm-4                            120.4k ±  9%
Files/workspace/untar20k-4                  958.1 ±  5%
Files/workspace/walk-4                     42.95k ± 19%
Files/workspace/rm-4                       16.84k ± 13%
Files/disk/untar20k-4                      1.806k ± 16%
Files/disk/walk-4                          49.67k ± 11%
Files/disk/rm-4                            38.57k ±  7%
Files/tmp/untar20k-4                       1.837k ±  8%
Files/tmp/walk-4                           52.38k ± 18%
Files/tmp/rm-4                             35.37k ± 15%
geomean                                    18.22k

                    │ bench/gvisor-container.txt │
                    │      guest-avail-MiB       │
Memory/idle-4                        2.036k ± 0%
Memory/afterFiles-4                  2.034k ± 0%
Memory/docker-4                      1.913k ± 0%
geomean                              1.993k

                    │ bench/gvisor-container.txt │
                    │          host-MiB          │
Memory/idle-4                         19.31 ± 1%
Memory/afterFiles-4                   416.8 ± 1%
Memory/docker-4                       66.80 ± 3%
geomean                               81.31
```

Notes on the numbers:

- **Start.** A new sandbox takes about 0.28 seconds from `sandpit create`
  to the end of its first exec. `cold` and `warm` have a large spread.
- **Exec.** One `sandpit exec` of `true` takes about 16 ms.
- **Sequential files.** `seqwrite256M_fsync` gives about 800 MiB/s in all
  locations. `seqread` in the guest (about 4.6 GiB/s) is faster than on the
  host (about 2.5 GiB/s). gVisor keeps the file in the memory of the
  Sentry, and `POSIX_FADV_DONTNEED` in the guest does not remove it. Thus
  `seqread` in the guest reads from memory.
- **Small files.** `untar20k` takes about 21 seconds in the workspace, and
  about 11 seconds on the disk and in `/tmp` of the sandbox. Each new file
  in the workspace goes through the gofer to the host. On the host, it
  takes about 7 seconds, with a large spread in this container. `walk` and
  `rm` in the sandbox are 3 to 10 times slower than on the host.
- **Visibility and replay.** The guest sees a new host file after about
  2 ms. The inotify event of the replay comes after about 54 ms, because
  the daemon collects the host events for 50 ms (`fsevents.Window`) before
  it sends them.
- **Memory.** An idle sandbox uses about 19 MiB on the host, and a sandbox
  with the Docker Engine and one container about 67 MiB. After
  `afterFiles`, the cgroup counter is about 417 MiB, because gVisor keeps
  the data of the files in the memory of the Sentry. `guest-avail-MiB`
  hardly changes (2,034 MiB against 2,036 MiB). Thus `MemAvailable` of a
  gVisor guest does not show this memory. Use `host-MiB`.

### Network and overhead, before and after

These numbers compare two builds of Sandpit on gVisor, in the development
container of the section before. "Before" is commit `8e94a1b`. "After" has
the changes that the notes below name. The runs alternated between the two builds. Other work used the
4 CPUs at the same time (load average 24 to 72), so the times are much
longer than on a quiet host. Compare only the two columns. The CPU time of a
transfer is that of the daemon, the helper and gVisor. The date is
2026-12-25.

| What | Before | After |
| --- | --- | --- |
| 500 new connections, 20 at the same time: all of them | 66.5 s | 3.7 s |
| One new connection: median, 99th percentile, longest | 212 ms, 660 ms, 63.0 s | 113 ms, 352 ms, 425 ms |
| Download of 64 MiB: time, CPU time | 12.3 s, 3.07 s | 7.2 s, 1.85 s |
| Upload of 64 MiB: time, CPU time | 5.2 s, 1.43 s | 5.3 s, 0.96 s |
| Echo of a key in a terminal, quiet sandbox: median, 99th percentile | 8.7 ms, 31.2 ms | 8.0 ms, 24.9 ms |
| Echo of a key in a terminal, busy sandbox: median, 99th percentile | 21.2 ms, 53.7 ms | 20.1 ms, 62.0 ms |
| `seq 1 20000` in a terminal | 51.3 s | 34.4 s |
| `sandpit stop`, when the session of the agent ended before | 1.16 s | 0.31 s |
| `sandpit rm -f`, when the session of the agent ended before | 1.14 s | 0.37 s |
| `sandpit --help`: median time, median CPU time | 69.9 ms, 22.6 ms | 31.2 ms, 9.6 ms |

Notes on the numbers:

- **New connections.** The network stack kept the source port of a closed
  connection for 60 seconds. A new connection of the guest from the same
  port had to wait. Now the port is free at once.
- **Transfers.** The link between the gVisor guest and the helper has an MTU
  of 65,520 bytes, not 1,500 bytes. The same data thus needs fewer frames.
  See [internals.md](internals.md). The other backends keep 1,500 bytes.
- **Terminal output.** The guest agent joins small pieces of output that
  come one after the other. Most of the time that stays is the terminal of
  gVisor.
- **Echo of a key.** Each run has 100 samples, so the 99th percentile is one
  of the largest samples. The differences are noise: the echo did not
  become faster or slower.
- **Stop.** The daemon waited 500 ms for the Git guard at each stop, and
  looked for the end of the guest and of the helper only each 50 ms to
  100 ms.
- **CLI.** The parser of the OpenAPI document is not in the CLI any more. It
  took CPU time at each start of the program.

### libkrun and macOS

There are no results yet. The development container has no `/dev/kvm`, so
the libkrun numbers come from the `libkrun` job of `bench.yml`.

The vz numbers need a Mac, and `bench.yml` has no job for macOS. `make
bench` runs `make build`, which works only on Linux. On a Mac, build the
programs as in
[Build the vz backend from source](../install.md#build-the-vz-backend-from-source),
and give their folder in `SANDPIT_E2E_BIN`. Then run the benchmarks by
hand, with the time limit of `make bench`. `TMPDIR=/tmp` keeps the paths of
the test sockets short: a Unix socket path has at most 104 bytes on macOS.

```console
$ TMPDIR=/tmp SANDPIT_E2E_BIN=$PWD/out SANDPIT_E2E_BACKEND=vz go test -tags 'e2e bench' -run '^$' -bench . -count 10 -timeout 3h ./test/e2e
```

On vz, `memory_usage_bytes` comes from the guest agent: it is the memory
that programs in the sandbox use, with no page cache. Thus `host-MiB` of
`BenchmarkMemory` does not show the memory that the microVM uses on the
host. Do not compare this value with the value of another backend.
