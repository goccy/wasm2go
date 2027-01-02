# WASI runtime

When the input wasm imports `wasi_snapshot_preview1`, `wasm2go` emits a
native Go implementation of every preview1 call next to the translated
module. This page is the reference for configuring it.

| | |
|---|---|
| Dependencies | Go standard library only (`os`, `time`, `syscall`, `net`) |
| Platforms | every `GOOS` Go supports (linux, darwin, freebsd, netbsd, openbsd, dragonfly, solaris, illumos, aix, windows) |
| Default | the guest gets **nothing** of the host: see [Defaults](#defaults) |
| Entry points | `NewWASI(cfg WASIConfig)`, then `NewWithWASI(wasi)` |

Contents:

- [Quick start](#quick-start)
- [Generated files](#generated-files)
- [Defaults](#defaults)
- [`WASIConfig` at a glance](#wasiconfig-at-a-glance)
- [Opting in to host access](#opting-in-to-host-access)
- [Network and exec hooks](#network-and-exec-hooks)
- [Filesystem (`FS`)](#filesystem-fs)
- [Process identity (`Process`, `ProcessChanges`)](#process-identity-process-processchanges)
- [Clock (`MonotonicClock`)](#clock-monotonicclock)
- [Signals (`Signals`)](#signals-signals)
- [Children, fork and exec](#children-fork-and-exec)
- [Host databases and numbering](#host-databases-and-numbering)
- [File locks and FIFOs](#file-locks-and-fifos)

## Quick start

```go
fsys, err := mymodule.HostFS("/srv/data")
if err != nil {
	return err
}
defer func() {
	if err := fsys.Close(); err != nil {
		log.Print(err)
	}
}()
m := mymodule.NewWithWASI(mymodule.NewWASI(mymodule.WASIConfig{
	Args:   []string{"prog"},
	Stdout: os.Stdout,
	FS:     fsys,
}))
```

For multi-package output these names live in the `base` package
(`base.NewWASI`, `base.WASIConfig`, `base.HostFS`, ...), and
`NewWithWASI` stays in the module's package.

## Generated files

The per-platform parts of the runtime are emitted as auxiliary files
with build constraints (`wasip1_native_*.go`,
`wasip1_hostnumbers_*.go`) that must be written next to the main file:

- the `wasm2go` command writes them when given `-o`;
- a library caller writes `Result.AuxFiles` (multi-package output
  carries them in `Result.Files`).

## Defaults

The guest gets only what the configuration names. The zero
`WASIConfig{}`, which `New()` uses, gives it:

| Resource | Zero configuration |
|---|---|
| Arguments, environment | none |
| stdin | empty |
| stdout, stderr | discard what is written |
| Filesystem | none: nothing is preopened, every call on fd 3 fails with `EBADF`, fd 3 is an ordinary free number, and the guest's C library fails every path with `ENOENT` |
| Process spawn | denied |
| Socket operations the hooks gate | denied |
| `Process` | an isolated process (pid 42, ppid 1, every user and group id 0, no CPU time, umask 022) |
| `Signals` | an isolated guest: a `kill` of a process outside it fails with `ESRCH` |
| `Fork` | `fork` fails with `ENOSYS` |
| `Users`, `System`, `Services`, `Syslog`, `Numbering` | none: a lookup finds nothing (`ENOENT`), `uname` and `syslog` fail with `ENOSYS`, and the guest keeps its own numbers |

## `WASIConfig` at a glance

| Field | Controls | Host-backed value |
|---|---|---|
| `Args`, `Env`, `Stdin`, `Stdout`, `Stderr` | arguments, environment, standard streams | `HostWASIConfig()` |
| `FS` | every path the guest names | `HostFS(root)`, `NewMemFS` |
| `NetAccess` | accepts, receives and sends of sockets | `AllowAllNetAccess` |
| `Dial` | connects, and datagram sends to an address | `AllowAllDial` |
| `Listen` | a socket taking an address others reach it at | `AllowAllListen` |
| `Resolve` | name lookups | `AllowAllResolve` |
| `Exec` | `proc_spawn` and `proc_exec` | `AllowAllExec` |
| `Process` | what the guest reads of its process | `HostProcess()`, `HostProcessUmask(umask)` |
| `ProcessChanges` | the changes the guest makes to its process | `HostProcessChanges()` |
| `MonotonicClock` | `CLOCK_MONOTONIC` | `HostMonotonicClock()` |
| `Signals`, `TakeSignal`, `SignalIgnored` | signals in and out of the guest | supplied by the embedder |
| `Children` | how the guest's children relate to the host's | supplied by the embedder |
| `Fork` | the instance a `fork` child runs in | `CopyForker` |
| `Users`, `System`, `Services`, `Syslog`, `Numbering` | host databases and number spaces | `HostUsers(report)`, `HostSystem()`, `HostServices(report)`, `HostSyslog()`, `HostNumbering()` |
| `Errors` | the errors the guest cannot be given (nil drops them) | supplied by the embedder |

The remaining fields (`Files`, `HostDescriptors`, `IPC`, `Syscalls`,
`Chdir`, `Setenv`, `CommandDir`, `StartProcess`, `LocalZone`, `ZoneInfo`)
are documented on `WASIConfig` in the generated package.

## Opting in to host access

Host access is opt-in: `HostFS(root)`, `AllowAllNetAccess`,
`AllowAllDial`, `AllowAllListen`, `AllowAllResolve`, `AllowAllExec`, or
`HostWASIConfig()` for what the host process has and cannot fail to
give (its args, environment, stdio, the whole host filesystem, its
local time zone, its user, group and services databases and its
`uname`, with every hook allowing). `HostWASIConfig()` leaves `Process`
nil.

`HostFS`:

- `HostFS("")` is an error.
- `HostFS` of a directory other than `/` is built on `os.Root`, which
  refuses a symbolic link that leads out of it with `EACCES`. A name
  with a trailing `/` is refused so only by the `os.Root` of Go 1.25.12
  or later in the 1.25 series, 1.26.5 or later in the 1.26 series, and
  any later release, so the module the runtime is generated into must
  be built with one of those.
- The symbolic links the guest creates may still point anywhere for a
  reader on the host.
- The directory must be one that may be searched, and it is held open
  until the FS's `Close` method is called.

## Network and exec hooks

A nil hook denies.

| Hook | Gates |
|---|---|
| `NetAccess` | the accepts, receives and sends of sockets (`sock_accept`, `sock_recv`, `sock_send`, and `fd_read` and `fd_write` of a socket) |
| `Dial` | `sock_connect` and `sock_connect_addr` and every send of a datagram to an address |
| `Listen` | a socket's taking an address others reach it at (`sock_bind_addr`, the `sock_listen` of an unbound socket, and the first send to an address of an unbound datagram socket) |
| `Resolve` | the name lookups (`sock_getaddrinfo`, `sock_resolve`, `sock_host_by_name`, with the name) and `sock_reverse_addr` (with the address in text) |
| `Exec` | `proc_spawn` and `proc_exec`, with the `ExecRequest` the command is started from |

Details:

- **`Resolve`**: an address written in numbers, and the empty host of
  `sock_getaddrinfo` (`INADDR_ANY`), are no lookup and are not asked
  about. A signal ends a lookup with `EINTR`.
- **`Exec`**: the `ExecRequest` carries the command's executable, its
  arguments, its whole environment and its working directory (the root
  of the `FS` for an empty one). A name without a `/` is looked up in
  the guest's `FS` as musl's `execvp` does, but in the `PATH` of the
  envp the guest passes, not of the caller's `environ` (the two differ
  only when `posix_spawnp` is given an envp with another `PATH`).
- **Commands**: a command is a process of the host. It sees the host's
  filesystem, not the `FS`, and is started only with an `FS` that is a
  `HostRootFS` (`HostFS("/")`), by the host's paths of its names
  (`ENOSYS` with any other `FS`).
- **Sockets**: a socket (`sock_open`, `sock_socketpair`, `sock_socket`)
  is one socket of the host's from its making to its close. A
  Unix-domain socket's path is a file of the host only with an `FS`
  that is a `HostRootFS` (`HostFS("/")`), and `ENOTSUP` with any other
  `FS`.
- **Not gated**: `sock_shutdown`, the socket options and timeouts
  (`sock_setopt`, `sock_getopt`, `sock_timeout`) and `pipe` consult no
  hook.

## Filesystem (`FS`)

### Paths

- The `FS` is given every guest path in one form, the one
  `io/fs.ValidPath` accepts (`.` for the root), with a trailing `/`
  when the guest asks for a directory.
- The runtime resolves `..` itself, after the symbolic links before it
  as the system does (`..` of the root is the root).
- The names of the guest's own descriptors (`/dev/fd/N`,
  `/proc/self/fd/N`, `/dev/stdin`, ...) are resolved without the `FS`
  by every path operation, and by those that take no directory
  descriptor even when there is no `FS`.

### Directory descriptors

A path call takes any directory descriptor:

- Of an `FS` that is an `OpenRootFS`, a directory the guest opens is
  also opened as an `FS` of its own (`OpenRoot`), and a name relative
  to its descriptor without `..` is given to that `FS`, which finds the
  directory wherever it is now.
- A name with `..`, and every name of an `FS` that is no `OpenRootFS`
  or whose `OpenRoot` is `errors.ErrUnsupported`, is found from the
  path the directory was opened under, and given to the `FS` itself.

### Methods

- `FS` has the methods of `*os.Root`, with the names and signatures
  `os.Root` gives them (`OpenFile`, `Mkdir`, `Chmod`, `Chown`,
  `Lchown`, `Chtimes`, `Rename`, `Stat`, `Lstat`, `Readlink`, `Link`,
  `Symlink`, `Close`), and `File` those of `*os.File`.
- Where WASI needs what `os.Root` has no method for, `FS` has one more:
  `Unlink` and `Rmdir` in place of `Remove` (each refuses the other
  kind of file), `Lchtimes`, and an `OpenFile` that honours
  `syscall.O_NOFOLLOW` as `os.OpenFile` does.

### Optional interfaces

What an `FS` can do beyond `FS`'s methods it says by the optional
interfaces it implements, which the runtime asks for and nothing else.
An `FS` that wraps another keeps what the other does by calling its
methods, and what it can do beyond them by implementing the same
interfaces.

| Interface | Adds | Without it |
|---|---|---|
| `OpenRootFS` | `OpenRoot`, as `os.Root`'s: a directory as an `FS` of its own, which finds the directory wherever it is now. `HostFS`'s and `NewMemFS`'s are; the whole host filesystem's `OpenRoot` is `errors.ErrUnsupported` but on Linux and darwin | names are found from the path the directory was opened under |
| `AccessFS` | `access`. `HostFS`'s ask the host, for the host process's ids, but for a `HostFS` of a directory on darwin and a name that is a symbolic link of one on Linux, answered by the mode bits; `NewMemFS`'s allows what its `open` allows | `access` is answered by the mode bits its `Stat` reports, for the ids of `Process` (`W_OK` of a file a policy refuses to write may be allowed) |
| `HostRootFS` | commands and Unix-domain socket paths (`HostFS("/")`) | no commands, no Unix-domain socket paths |
| `MkfifoFS` | `mkfifo` (`HostFS("/")`) | no FIFOs |
| `LockFS` | `flock` (`HostFS` and `NewMemFS`) | no `flock` |
| `ChtimesFile` (of its files) | the times of a file set through its descriptor | the times are set by the file's name |

### Writing a policy

A policy on files is an `FS` that wraps another and refuses what the
policy refuses with `fs.ErrPermission`, which the guest sees as
`EACCES`, as one wraps an `*os.Root`.

- A wrapper is an `OpenRootFS` only by implementing `OpenRoot` and
  wrapping the `FS` it returns: one that does not still sees every
  name.
- A call on a descriptor (`fd_filestat_set_times`, `fd_chmod`,
  `fd_chown`, ...) goes to the `File` the `FS` returned, so a policy
  wraps those too.

This one lets the guest change nothing, in the directories it opens
too:

```go
type readOnly struct{ mymodule.FS }

func (r readOnly) OpenFile(name string, flag int, perm os.FileMode) (mymodule.File, error) {
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0 {
		return nil, fs.ErrPermission
	}
	f, err := r.FS.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return readOnlyFile{f}, nil
}
func (r readOnly) OpenRoot(name string) (mymodule.FS, error) {
	inner, ok := r.FS.(mymodule.OpenRootFS)
	if !ok {
		return nil, errors.ErrUnsupported
	}
	dir, err := inner.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	return readOnly{dir}, nil
}
func (readOnly) Mkdir(string, os.FileMode) error              { return fs.ErrPermission }
func (readOnly) Chmod(string, os.FileMode) error              { return fs.ErrPermission }
func (readOnly) Chown(string, int, int) error                 { return fs.ErrPermission }
func (readOnly) Lchown(string, int, int) error                { return fs.ErrPermission }
func (readOnly) Chtimes(string, time.Time, time.Time) error   { return fs.ErrPermission }
func (readOnly) Lchtimes(string, time.Time, time.Time) error  { return fs.ErrPermission }
func (readOnly) Unlink(string) error                          { return fs.ErrPermission }
func (readOnly) Rmdir(string) error                           { return fs.ErrPermission }
func (readOnly) Rename(string, string) error                  { return fs.ErrPermission }
func (readOnly) Symlink(string, string) error                 { return fs.ErrPermission }
func (readOnly) Link(string, string) error                    { return fs.ErrPermission }

type readOnlyFile struct{ mymodule.File }

func (readOnlyFile) Chmod(os.FileMode) error { return fs.ErrPermission }
func (readOnlyFile) Chown(int, int) error    { return fs.ErrPermission }
```

## Process identity (`Process`, `ProcessChanges`)

`Process` supplies the values the guest reads of its process: what
`getpid`, `getppid`, the `getuid` family, `getgroups`, `getpriority`
and `times()` report, the pid whose `/proc/PID/fd` lists the guest's
descriptors, and the umask the guest starts with. A nil one is an
isolated process (pid 42, ppid 1, every user and group id 0, no CPU
time, umask 022). `HostProcess()` returns the host process's, or an
error where its umask cannot be read without changing it;
`HostProcessUmask(umask)` is the same with the umask given.
`HostWASIConfig()` leaves `Process` nil.

`Process` only reads; `ProcessChanges` makes the changes: the
`setuid` family, `setgroups`, `setpriority`, `umask`, `setpgid` and
`setsid` of the guest of the fork family's root instance, and tells
the process group the family starts in and that of a process outside
the family (`Pgid`). `Process` reads what they change,
so a `ProcessChanges` needs a `Process` (`NewWASI` panics without one).
A forked instance's guest changes its nice value and umask alone, and
keeps the ids and groups of the process the `ProcessChanges` changes:
a change of them fails with `EPERM`, but for one that leaves them as
they are (`setuid(getuid())`). A guest drops privileges before it
forks. A nil `ProcessChanges` changes nothing (`ENOSYS`, and a `umask`
of the instance's alone). `HostProcessChanges()` makes the changes the
host process's. A program that used `HostProcess()` for the changes as
well sets both:

```go
proc, err := mymodule.HostProcess()
// ...
cfg := mymodule.WASIConfig{Process: proc, ProcessChanges: mymodule.HostProcessChanges()}
```

Each instance's umask is its own. On Linux the files, directories and
FIFOs an instance makes on the host's filesystem, and the commands it
starts, are made on an OS thread of the instance's whose umask is the
instance's (`unshare(CLONE_FS)`), so that the kernel takes it out.
Where `unshare(2)` is refused (Docker's default seccomp profile), and
on other systems, the runtime takes the instance's umask out of the
mode of what it makes, and the host process's umask applies as well
(on darwin the runtime puts back what that takes out); a command the
instance starts gets the host process's umask only. The
thread is never ended: once the instance is closed (`CloseAll`, or the
garbage collector collecting an instance dropped without it), it is kept
for the next instance that needs one.

`Process` also answers `getgroups`; an isolated process is in no
supplementary group, has the nice value 0 and changes nothing
(`ENOSYS`).

## Clock (`MonotonicClock`)

`MonotonicClock` reads the guest's monotonic clock (`CLOCK_MONOTONIC`),
in nanoseconds: what `clock_time_get` reports, what a clock
subscription of `poll_oneoff` on it waits for (relative or absolute),
and what the interval timer (`setitimer`, `alarm`) counts. Such a wait
never ends before the clock reads its end, so that a guest's sleeps and
timeouts agree with the clock it reads: the host's timers count the
time left at the last reading, and the clock is read again, the wait
going on for what is still left. With a clock faster than the host's
timers, a wait ends when they have counted what was left; with one
that is slower, coarser or stands still, it waits again each time
until the clock moves on to the end. A nil one counts from `NewWASI`.
A forked instance reads its parent's clock.

`HostMonotonicClock()` returns a reader of the clock the Go runtime's
timers count, by which the guest's waits then end: `CLOCK_MONOTONIC`
on Linux, the BSDs, Solaris and illumos; `mach_absolute_time` on macOS,
which is `CLOCK_UPTIME_RAW` and not `CLOCK_MONOTONIC` (it stands still
while the system sleeps, and the two part by the time the system has
slept: an embedder whose guest is to read macOS's `CLOCK_MONOTONIC`
supplies a `MonotonicClock` of its own that reads it); the interrupt
time (`QueryInterruptTime`) on Windows; and `CLOCK_REALTIME`, the one
the Go runtime counts by there, on AIX.

## Signals (`Signals`)

`Signals` connects the guest's signals with what is outside it: its
`Kill` is given the guest's `kill` of a process that is not the
guest's own (not the guest, not a child or fork it made) or of a
process group that is none of the family's (`kill(-1)` reaches the
family but the guest), and its
`Dispositions` is told the signals the guest handles, ignores and
blocks whenever they change, with the reporting instance as the
`SignalTarget` to post that guest's signals to (a forked instance shares
its parent's `Signals`). Signal numbers are the guest's (Linux
numbering); a raise of a WASI signal is turned into it. A nil one is an
isolated guest: such a `kill` fails with `ESRCH`. Signals reach the
guest through `PostSignal`, which delivers them as `kill` does to the
guest's process (the command the guest has become after `exec`), or
through `DeliverSignal` with a `SignalReach`: `ReachProcess` as
`PostSignal`, `ReachGuest` to the guest alone, dropped once it has
become a command, for a signal the command gets where the host process
got it too (a terminal's interrupt). `TakeSignal` is offered the
signals the runtime raises for a guest itself (the interval timer's
`SIGALRM`, a child's `SIGCHLD` once its status can be waited for, a
`kill` of its own pid, a raise, the `SIGPIPE` of a write that fails
with `EPIPE`) before the guest is given them; one it takes is not the
guest's. `SignalIgnored` is asked of a signal the guest leaves at its
default action whether the process the guest runs as ignores it by an
action the guest did not set (inherited when the process started, or
set by code outside the guest); the guest then takes `SIG_IGN` as its
own action. A nil one is an isolated guest, which starts with every
signal at its default action.

## Children, fork and exec

### Pid tokens

`ForkProc` forks an instance that its parent waits for, under a pid
token the fork knows as its own. The pid tokens of the forks and the
commands a guest starts are numbers from 4194304 up, above every pid
Linux and darwin hand out, so a token passed outside the guest names no
process of the host.

### `Children`

`Children` relates the guest's children to the host process's: its
`CommandPID` decides, for each command a guest starts on Linux and
darwin, whether the guest knows it by its host pid instead of a token;
such a command is reaped on the host only once the guest has waited
for it (or nobody is left to), so its pid names no other process
meanwhile. Its `Adopt` is asked by a guest's `waitpid` for a pid that
is no process of the fork family nor a command the runtime started,
and makes a child of the host process that the runtime did not start
(one native code spawned) a child the guest waits for, signals and
gets `SIGCHLD` for; its `release` is called once the guest has
collected the status, for the embedder to reap it. A nil `Children`
gives every command a token and adopts nothing.

### `Fork`

`Fork` makes the instance the child of the guest's `fork`
(`proc_fork`) runs in; a nil one fails it with `ENOSYS`, and so does a
module with an element segment at the value of an imported global.
`CopyForker`
copies the forking instance: its memory (into the Go heap, the whole
memory at each fork), its globals, its memory's ceiling, its dropped
data segments and the end of its data, with the parent's other
imports. The child is
a pseudo-process: its host state comes from `ForkProc` (the
descriptors share their open file descriptions with the parent's), it
runs on a goroutine of its own through the module's export
`__wasip1_posix_extension_fork_child`, whose result is its exit
status, and it has only the forking thread: as in a POSIX fork, a
lock another thread held stays held in the child. A trap ends it as
`SIGABRT` does and is told `Errors`. The parent waits for it, signals
it and gets `SIGCHLD` as for any child. An embedder that wraps a
`Forker` is called back with each child's status when it ends (every
process of the fork family forks through the same `Forker`).

### Process groups and sessions

The fork family keeps its process groups and sessions (`getpgid`,
`setpgid`, `setsid`): a process starts in its parent's group and
session, and the root instance in the group its `ProcessChanges`
tells (its own pid without one) and in the host process's session.
The root's guest changes its own group and session through its
`ProcessChanges`, every other process through the family. A command
the guest starts is put in a group of the host's for its group: the
host process's for the group the host process is in, and otherwise a
group of the host's that the group's first command leads and the
later ones join; a command of a session that is not the host
process's leads a session of the host's of its own. A `kill` of a
group reaches the family's processes in it and, through the host's
group, the processes the commands started in it. The first command of
a group stays unreaped while the group has other members, so that the
group's number stays its own. Where the host has no process groups
(Windows), every command is in the host process's.

### Controlling terminal

The controlling terminal of the host process's session is the host
process's: `fd_ioctl`'s `TIOCGPGRP` and `TIOCSPGRP` (`tcgetpgrp`,
`tcsetpgrp`) read and set its foreground group as the family's, the
host process's own group standing for the group the host process is
in, and a group of the host's for another. A group that has no command
yet becomes the foreground one when its first command starts. The
runtime changes the foreground group with `SIGTTOU` blocked, as a job
control shell ignores it. Another session of the family has no
controlling terminal.

### `exec`

`exec` is emulated, as Cygwin does: the guest starts the command with
its descriptors 0, 1 and 2 (in the group and session its process is
in), and once it has started, the process keeps its pid, its
descriptors are closed, and the guest waits for the command and ends
as it ended (`WasiExitError` or `WasiSignalError`, as an exit or a
kill of its own). A signal for the process from then on is the
command's, and so is a signal pending for the process or the exec'ing
thread that this thread does not block; `KillCommands` kills it as well. The `Signals` is told then that
the process handles every signal but the ones of no effect and the ones
the guest ignored, which stay ignored across the exec, so that a relay
of the host process's signals sends them on to the command.

## Host databases and numbering

| Field | Is | Host-backed value |
|---|---|---|
| `Users` | the user and group database (`getpwnam`, `getgrgid`, `getpwent`, ...) | `HostUsers(report)` |
| `System` | what `uname` and `gethostname` report | `HostSystem()` |
| `Services` | the services database (`getservbyname`, `getservbyport`) | `HostServices(report)` |
| `Syslog` | the system logger of `openlog` and `syslog` | `HostSyslog()` |
| `Numbering` | gives the guest the numbers of another system in place of those of its own C library | `HostNumbering()` (the host's error numbers, signals, flags and socket options, ... on Linux and darwin) |

A nil one is none: a lookup finds nothing (`ENOENT`), `uname` and
`syslog` fail with `ENOSYS`, and the guest keeps its own numbers.

## File locks and FIFOs

- The guest's `flock` locks a file of an `FS` that is a `LockFS` (what
  `HostFS` and `NewMemFS` return).
- `fcntl`'s record locks are the host's, and `mkfifo` makes a FIFO of
  an `FS` that is a `MkfifoFS` (`HostFS("/")`).
- A record lock is the instance's, as a process's: a forked copy does
  not inherit it, the instances of a generated package exclude each
  other, and the instance's close of any descriptor of the file
  releases it.
- The host's locks exclude the other processes: on Linux those of one
  open file description of the file the runtime opens again, elsewhere
  the host process's, which a close of any descriptor of the file in
  the host process releases (see `Fd_lock`).
- A lock or an open of a FIFO that waits ends with `EINTR` when a
  signal is posted to the guest; an open of a FIFO with `O_NONBLOCK`
  does not wait.
- A blocked `F_SETLKW` for another process's lock cannot be called off:
  when it is granted after the guest was told `EINTR`, the host's locks
  of its range are brought back to the instances' locks.
