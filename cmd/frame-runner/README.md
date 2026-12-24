# frame-runner

`frame-runner` starts the processes of [managed units](../../runtime/managed/README.md)
and proves their exit. It can outlive the Host that uses it. A driver starts it
when `managed.NewDaemon` is its supervisor. An operator can also run it, and the
driver then connects with `managed.DialSupervisor`:

```sh
frame-runner --directory /var/lib/frame-runner --socket /var/lib/frame-runner/control.sock
```

The Host and the runner must come from the same Frame release.

## State directory

The runner keeps its journal, the proofs of exits and copies of running
executables in `--directory`. `--socket` is an absolute path inside it. One
runner at a time can own the directory. Do not move or edit it while the runner
works. A damaged journal stops the runner from starting; it is never replaced by
an empty one.

- Unix: nobody else may be able to write to the directory or replace one of its
  parents. The filesystem must support `flock` and allow execution. The operating
  system limits the length of a socket path to about 100 bytes.
- Windows: the directory must be on NTFS and closed to other users. The endpoint
  is a named pipe that only the current user can open.

## Processes

- The command is an absolute path with its SHA-256 digest. There is no `PATH`
  lookup and no shell.
- The runner executes a verified copy, so a program cannot find files next to its
  own executable. The copy keeps the file name, and `argv[0]` is the original
  path.
- Only the given environment reaches the process. On Windows it must contain
  `SystemRoot`. The runner stores neither the environment nor the arguments.
- A process writes its standard error to the standard error of the runner.
- An executable can have 512 MiB. The runner tracks at most 4096 processes that
  still run or whose exit the Host has not acknowledged.

By default a proof covers only the process that the runner started. A plugin that
starts more processes needs one of these flags:

| Flag | Platform | Effect |
| --- | --- | --- |
| `-cgroup-root` | Linux | Starts each process in its own group below this delegated cgroup v2 directory. The exit also needs an empty group. |
| `-windows-jobs` | Windows | Starts each process in its own Job Object. The exit also needs an empty job. |

Processes have the privileges of the runner. Do not give a plugin the right to
leave its group.

## Stop

An interrupt or termination signal stops every process and waits for its exit. If
an exit cannot be confirmed, the runner says so and keeps running. Repair the
cause and send the signal again.

After a crash, a new runner cannot prove what became of the earlier processes. It
never acts on their PIDs, and their attempts stay unsettled.
