---
id: instance_hardening
sidebar_position: 105
title: Instance hardening
---

# Instance hardening
<!-- SPDX-License-Identifier: CC-BY-4.0 -->

CloudNativePG can apply Linux kernel restrictions to the processes of an
instance Pod. The [instance manager](instance_manager.md) applies them before
it starts PostgreSQL, and every process that PostgreSQL starts inherits them.
One feature protects the instance manager process itself.

Instance hardening is off by default. You enable it per `Cluster`, one feature
at a time. The restrictions add to the security context of the Pod, which is
described in [Security](security.md#pod-and-container-security-contexts). They
do not replace it.

## Features

| Feature | Applies to | Effect | Requirements |
| --- | --- | --- | --- |
| `no-dumpable` | Instance manager (PID 1) | Other processes with the same user ID cannot read the memory, environment or file descriptors of the instance manager, and cannot attach a debugger to it. | None. |
| `mdwe` | PostgreSQL process tree | Memory cannot be writable and executable at the same time, and cannot become executable after its creation. Disables the LLVM JIT. | Linux 6.3 or later. |
| `landlock` | PostgreSQL process tree | Limits reads and writes to the paths that the instance needs. The ServiceAccount token is not one of them. Moves the instance manager binary to `/controller/bin/manager`. | Landlock ABI 2 (Linux 5.19) or later. |
| `landlock-exec` | PostgreSQL process tree | Limits program execution to the directories of the image and the instance manager binary. | Landlock ABI 1 (Linux 5.13) or later. Moves the instance manager binary, as `landlock` does. |
| `landlock-net` | PostgreSQL process tree | Limits TCP `bind` to the PostgreSQL port, and optionally TCP `connect` to a list of ports. | Landlock ABI 4 (Linux 6.7) or later. Use together with `seccomp`. |
| `landlock-scope` | PostgreSQL process tree | Denies signals and abstract UNIX socket connections to processes outside the PostgreSQL process tree, such as the instance manager. | Landlock ABI 6 (Linux 6.12) or later. |
| `seccomp` | PostgreSQL process tree | Denies a list of system calls, socket types and executable shared memory, on top of the seccomp profile of the container. | `amd64` or `arm64`. No `io_uring` I/O method. |
| `seccomp-log` | PostgreSQL process tree | Same filters as `seccomp` in audit mode: the kernel logs each call that `seccomp` would deny, and allows it. | `amd64` or `arm64`. Cannot be combined with `seccomp`. |

## Enable instance hardening

The instance manager reads the environment variable `CNPG_INSTANCE_HARDENING`
when it starts. The value is a comma-separated list of features. An empty or
unset variable turns instance hardening off.

The `spec.env` field of a `Cluster` rejects names that start with `CNPG_`.
Put the variable in a ConfigMap in the namespace of the `Cluster`, and
reference the ConfigMap from `spec.envFrom`. There is no operator-wide
setting and no field in the `Cluster` API.

Start with this configuration. It protects the instance manager and audits the
system calls that `seccomp` would deny, without denying them:

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: instance-hardening
data:
  CNPG_INSTANCE_HARDENING: "no-dumpable,seccomp-log"
---
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: cluster-example
spec:
  instances: 3

  envFrom:
    - configMapRef:
        name: instance-hardening

  storage:
    size: 1Gi
```

When the audit log shows no denials that matter for your workload, enable the
restrictions that do not depend on paths or ports:

```yaml
data:
  CNPG_INSTANCE_HARDENING: "no-dumpable,mdwe,seccomp"
```

Then add the Landlock features. With `landlock-net`, list the TCP ports that
PostgreSQL and the programs that it runs connect to in
`CNPG_INSTANCE_HARDENING_TCP_CONNECT`, in the same ConfigMap:

```yaml
data:
  CNPG_INSTANCE_HARDENING: "no-dumpable,mdwe,landlock,landlock-exec,landlock-net,landlock-scope,seccomp"
  CNPG_INSTANCE_HARDENING_TCP_CONNECT: "5432,8010,443"
```

The order of the names in the list does not matter. Spaces around the names and
duplicate names are ignored. An unknown name, or `seccomp` together with
`seccomp-log`, is an error: the instance manager does not start, and the Pod
does not become ready. An invalid port in `CNPG_INSTANCE_HARDENING_TCP_CONNECT`
stops PostgreSQL from starting.

!!! Important
    A feature that cannot be applied stops PostgreSQL from starting. Check
    the requirements of each feature on every node that can run an instance
    Pod before you enable it. See [Roll out](#roll-out).

## How it works

The instance manager runs as PID 1 of the `postgres` container. With
`no-dumpable`, it changes its own process attributes first thing at start.

For the features that apply to the PostgreSQL process tree, the instance
manager starts PostgreSQL through a launcher: a hidden subcommand of its own
binary, `manager instance harden-exec`. The launcher applies the features to
itself in a fixed order, `mdwe` first, then the Landlock rules, then the
seccomp filters, and then replaces itself with `postgres`. The launcher shows
up in the process list of the Pod only for an instant.

The kernel keeps these restrictions across `fork` and `execve`, and no process
can remove them. Every process descended from the postmaster runs with them:

- backends and background workers,
- the WAL archiver, and the WAL archive and restore commands that it runs,
  including the instance manager binary and pgBackRest when they run as these
  commands,
- programs that a session starts, for example with `COPY ... PROGRAM` or
  through a procedural language that is not trusted.

pgBackRest runs inside the restricted tree when it archives or restores WAL,
so the Landlock rules keep its configuration in `/controller/pgbackrest`,
which holds the object store credentials, and the workload identity token
files readable. Instance hardening cannot hide them from a PostgreSQL backend.

If a feature cannot be applied, the launcher exits with an error that names the
feature, and PostgreSQL does not start. The launcher never starts PostgreSQL
with only some of the requested features.

The instance manager logs the features it reads from the variable when it
starts, and the features it applies each time it starts PostgreSQL.

### Scope

Instance hardening does not apply to:

- processes that the instance manager starts itself rather than through
  PostgreSQL, such as `pg_ctl`, `pg_rewind`, `pg_controldata` and the backups
  that the instance manager runs,
- `kubectl exec` sessions,
- sidecar containers,
- the bootstrap, join, restore and major upgrade Jobs,
- poolers.

After an [in-place update of the instance manager](installation_upgrade.md#in-place-updates-of-the-instance-manager),
the running postmaster keeps the restrictions that it started with. The new
instance manager applies `no-dumpable` to itself again. With `landlock` or
`landlock-exec`, the update replaces `/controller/bin/manager`, the target of
the `/controller/manager` link, so the running tree can execute the new
binary. A different list of features applies to PostgreSQL only after
PostgreSQL restarts, and a changed value of the variable reaches the instance
manager only when the container restarts, for example when the Pod is
recreated.

## `no-dumpable`

The instance manager clears its own `dumpable` flag with
`prctl(PR_SET_DUMPABLE, 0)`. The kernel then gives the files of the process in
`/proc` to `root`, and allows `ptrace` access only to processes with
`CAP_SYS_PTRACE`. The containers of an instance Pod drop all capabilities by
default.

As a result, other processes with the same user ID in the container, such as
PostgreSQL backends, programs that they start, and `kubectl exec` sessions,
cannot attach to the instance manager with `ptrace`, and cannot read
`/proc/1/mem`, `/proc/1/environ`, `/proc/1/maps`, `/proc/1/fd` and similar
files. The command line and the status of the process stay visible.

The kernel sets the flag again on each `execve`. After an in-place update of
the instance manager, the new instance manager clears it again first thing at
start. Between the `execve` and that call there is a short interval in which
the new instance manager has the flag set.

Side effects:

- The instance manager does not write a core dump, and debuggers cannot attach
  to it.
- The instance manager cannot write its own `/proc/self/coredump_filter`. The
  launcher writes the filter that the `cnpg.io/coredumpFilter` annotation sets
  for PostgreSQL instead (see
  [PostgreSQL core dumps](troubleshooting.md#postgresql-core-dumps)). A change
  to the annotation takes effect when PostgreSQL restarts.

`no-dumpable` does not hide what PostgreSQL receives on purpose. PostgreSQL
inherits the environment variables of the container, and files that the shared
user ID can read stay readable. The feature leaves no log or audit record.

## `mdwe`

The launcher calls `prctl(PR_SET_MDWE, PR_MDWE_REFUSE_EXEC_GAIN)`
(memory-deny-write-execute). From then on, the kernel refuses a memory mapping
that is writable and executable at the same time, and refuses to make an
existing mapping executable. The `mmap` or `mprotect` call fails with `EACCES`
("Permission denied").

The kernel keeps the setting across `fork` and `execve`, and it cannot be
cleared. It needs Linux 6.3 or later. On an older kernel the call fails with
`EINVAL`, and PostgreSQL does not start.

Executable mappings of files on disk still work, so shared libraries and
extensions load as usual. Code generated at run time does not:

- The LLVM JIT of PostgreSQL cannot make its code executable. The instance
  manager starts PostgreSQL with `-c jit_provider=disabled_by_mdwe`, a provider
  that does not exist. PostgreSQL then runs every query without JIT and logs
  no error. `jit_provider` shows `disabled_by_mdwe`, and `jit` can still show
  `on`. Users cannot change `jit_provider`.
- An extension or procedural language that generates machine code at run time,
  for example one with a JIT-based language runtime, fails.

`mdwe` leaves no audit record. It does not prevent:

- a second, writable mapping of the same memory, for example an alias of
  shared memory. The `seccomp` feature denies the anonymous and System V
  variants, so use `mdwe` together with `seccomp`,
- a process from mapping as executable a file that it wrote itself,
- writes through `/proc/self/mem`. The `landlock` feature denies them.

The first case needs a Linux security module profile, such as AppArmor or
SELinux, or volumes mounted with `noexec`.

## Landlock

[Landlock](https://docs.kernel.org/userspace-api/landlock.html) is a Linux
security module that an unprivileged process applies to itself. The launcher
creates one Landlock domain for each Landlock feature, and every process of the
tree inherits them. The domains stack, and an operation must pass all of
them. Landlock needs no profile on the node, but the kernel must
have Landlock enabled: `/sys/kernel/security/lsm` must contain `landlock`.

Each feature needs a minimum Landlock ABI version. On a kernel without Landlock,
or with an older ABI, the launcher fails with an error that names the feature
and the ABI, and PostgreSQL does not start. On a newer ABI than the minimum, a
feature uses the newer rights that it knows of:

| Landlock ABI | Linux | Adds |
| --- | --- | --- |
| 3 | 6.2 | `landlock` restricts `truncate`. |
| 5 | 6.10 | `landlock` restricts `ioctl` on device files, except `/dev/null`. |
| 7 | 6.15 | The kernel audits each denial. See [Denials](#denials). |

The Landlock features set `no_new_privs`, as `seccomp` does.

## `landlock`

The tree can read and write only the paths in this table. Any other access
fails with `EACCES` ("Permission denied").

| Access | Paths |
| --- | --- |
| Read | `/usr`, `/bin`, `/sbin`, `/lib`, `/lib64`, `/opt`, `/etc`, `/sys`, `/proc`, `/plugins`, `/extensions`, `/projected`, `/controller/certificates`, `/controller/pgbackrest`, `/controller/external`, `/controller/bin`, and the directories of the files in `AWS_WEB_IDENTITY_TOKEN_FILE` and `AZURE_FEDERATED_TOKEN_FILE` |
| Read and write | `/var/lib/postgresql`, `/dev/shm`, `/controller/run`, `/controller/tmp`, `/controller/wal-archive-spool`, `/controller/wal-restore-spool` |
| Read and write existing files | `/dev`, `/controller/log` |

The Pod mounts one scratch volume at `/run`, `/tmp` and `/controller`, and the
ServiceAccount token is in `/run/secrets/kubernetes.io/serviceaccount`. A
Landlock rule covers everything below its directory, so no rule names one of
these three directories. The tree cannot read the token, and cannot write to
`/tmp`, `/run` and `/controller` themselves. If a token file of the
environment is in a directory that also holds the ServiceAccount token,
PostgreSQL does not start.

A rule cannot name a missing path. The launcher creates the directories under
`/controller` that the instance manager creates only after PostgreSQL starts,
and skips other missing paths, such as `/lib64` on `arm64`.

`archive_command` and `restore_command` execute the instance manager. A rule
on the file would not survive an
[in-place update of the instance manager](installation_upgrade.md#in-place-updates-of-the-instance-manager),
which replaces the file. The instance manager therefore moves its binary to
`/controller/bin/manager` when it starts, and makes `/controller/manager` a
symbolic link to it. A node policy that allows programs by their resolved path,
for example an exec allowlist of a runtime security agent, must allow
`/controller/bin/manager`.

Side effects:

- `/proc` is read-only, because a write right would also cover
  `/proc/self/mem`. The children of the postmaster keep its OOM score
  adjustment: the instance manager does not set `PG_OOM_ADJUST_FILE`.
- Extensions and programs that write outside the table fail, for example to
  `/tmp` or to the home directory of the user.
- A Landlock domain denies `ptrace` access to processes outside it, such as
  the instance manager.

## `landlock-exec`

The tree can execute programs only from `/usr`, `/bin`, `/sbin`, `/lib`,
`/lib64`, `/opt` and `/controller/bin`. A program written to the data volume,
to `/dev/shm` or to the scratch volume fails to start with `EACCES`.

The feature does not check memory mappings. A shared library on the data volume
still loads, and the dynamic loader can still run a program that it gets as an
argument.

## `landlock-net`

The tree can bind TCP sockets only to port 5432. When
`CNPG_INSTANCE_HARDENING_TCP_CONNECT` holds a comma-separated list of ports,
the tree can connect TCP sockets only to these ports. Without the list,
`connect` is not restricted. A denied `bind` or `connect` fails with `EACCES`.

The list must include every port that the tree connects to:

- 5432, for replicas that stream from the primary,
- 8010, the local web server of the instance manager, which `wal-archive` and
  `wal-restore` use,
- the ports of the object store and of pgBackRest, such as 443 and 8432,
- the ports of foreign servers of `postgres_fdw`, `dblink` and similar
  extensions.

Limits:

- The rules apply to ports, not to addresses. Use a Kubernetes network policy
  for rules by address.
- UDP is not covered.
- Landlock does not restrict Multipath TCP sockets. The `seccomp` feature denies
  them, so enable both.

## `landlock-scope`

The tree can send signals and connect to abstract UNIX sockets only inside the
tree. `kill` of the instance manager fails with `EPERM` ("Operation not
permitted"). The instance manager can still signal PostgreSQL, and the
postmaster can still signal its children.

## `seccomp`

The launcher installs two seccomp filters in the process, on top of the
profile that the container runtime applies (the `seccompProfile` of the
container, `RuntimeDefault` unless set otherwise, see
[Security](security.md#pod-and-container-security-contexts)). The filters
stack: the kernel evaluates all of them and applies the most restrictive
result. Instance hardening therefore can only restrict more than the runtime
profile, never less, and it needs no profile file on the node.

To install a filter without `CAP_SYS_ADMIN`, the launcher sets `no_new_privs`.
CloudNativePG containers already run with `allowPrivilegeEscalation: false`,
which sets the same flag.

The first filter makes every system call of a non-native ABI, such as a 32-bit
call on a 64-bit kernel, fail with `ENOSYS` ("Function not implemented").

The second filter allows every system call except those listed below, which
fail with `EPERM` ("Operation not permitted").

| Purpose | Denied system calls |
| --- | --- |
| Code without a file on disk | `memfd_create`, `memfd_secret`, `execveat` |
| Access to the memory or descriptors of another process | `ptrace`, `process_vm_readv`, `process_vm_writev`, `process_madvise`, `pidfd_getfd`, `kcmp` |
| Kernel interfaces that PostgreSQL does not need | `io_uring_setup`, `io_uring_enter`, `io_uring_register`, `userfaultfd`, `perf_event_open`, `bpf`, `add_key`, `request_key`, `keyctl`, `open_by_handle_at`, `name_to_handle_at`, `personality` |
| Namespaces and mounts | `unshare`, `setns`, `mount`, `umount2`, `pivot_root`, `chroot`, `open_tree`, `move_mount`, `fsopen`, `fsconfig`, `fsmount`, `fspick`, `mount_setattr`, `open_tree_attr` |

The second filter also restricts `socket`. It allows the families `AF_UNIX`,
`AF_INET` and `AF_INET6`, and `AF_NETLINK` with the protocol `NETLINK_ROUTE`
only. It denies Multipath TCP. It allows `socketpair` for `AF_UNIX` only. Any
other socket fails with `EPERM`.

These memory rules fail with `EACCES`, the same error as a mapping that `mdwe`
refuses. They close the gaps of `mdwe` described above:

- `mmap` of shared anonymous memory with `PROT_EXEC`,
- `shmat` with `SHM_EXEC`,
- `mremap` with an old size of 0, which creates a second mapping of shared
  memory.

Requirements and limits:

- Supported on `amd64` and `arm64` only. On another architecture PostgreSQL
  does not start.
- PostgreSQL 18 with `io_method = io_uring` cannot work, because `io_uring` is
  denied. Use `worker` or `sync`.
- The filter is a deny-list on top of the runtime profile, not a sandbox by
  itself. System calls that are not in the list pass to the runtime profile.
  It does not filter the namespace flags of `clone` and `clone3`.

## `seccomp-log`

`seccomp-log` installs the same filters as `seccomp` in audit mode. The kernel
writes an audit record for each call that `seccomp` would deny, and then
allows the call. Use it to find out what your workload needs before you
enable `seccomp`.

One exception: on `amd64`, system calls of the x32 ABI fail with `ENOSYS` in
both modes.

## Denials

| Cause | Error in the failing operation | Kernel audit record |
| --- | --- | --- |
| `seccomp`: denied system call or socket | `EPERM`, "Operation not permitted" | `type=SECCOMP`, `code=0x50000` |
| `seccomp`: memory rule | `EACCES`, "Permission denied" | `type=SECCOMP`, `code=0x50000` |
| `seccomp`: non-native ABI | `ENOSYS`, "Function not implemented" | `type=SECCOMP`, `code=0x50000` |
| `seccomp-log` | None, the call proceeds | `type=SECCOMP`, `code=0x7ffc0000` |
| `landlock`, `landlock-exec`, `landlock-net` | `EACCES`, "Permission denied" | `type=LANDLOCK_ACCESS`, with Landlock ABI 7 |
| `landlock-scope` | `EPERM`, "Operation not permitted" | `type=LANDLOCK_ACCESS`, with Landlock ABI 7 |
| `mdwe` | `EACCES`, "Permission denied" | None |
| `no-dumpable` | `EACCES` or `EPERM` on `/proc/1` files and `ptrace` | None |

The error appears in the PostgreSQL log as part of the message of the
operation that failed.

The audit records are on the node, not in the Pod. With `auditd` they are in
`/var/log/audit/audit.log`. Without it they go to the kernel log and the
journal, with the type number 1326. A record looks like this (shortened):

```
type=SECCOMP msg=audit(...): ... pid=12345 comm="postgres" exe="/usr/lib/postgresql/17/bin/postgres" sig=0 arch=c000003e syscall=319 compat=0 ip=... code=0x50000
```

The record names the process and its PID on the node, not the Pod. Map the PID
to a container with the tools of the node's container runtime, or use a node
agent that does it for you. To translate the system call number, run
`ausyscall x86_64 319` or `scmp_sys_resolver -a x86_64 319` (here,
`memfd_create`).

A `LANDLOCK_ACCESS` record names the denied right in its `blockers` field, for
example `fs.read_file` or `net.connect_tcp`, and the path or the port. A
`LANDLOCK_DOMAIN` record describes the domain. On a kernel with an older ABI,
Landlock denials leave no record.

Records depend on the configuration of the node: the kernel setting
`kernel.seccomp.actions_logged` must contain `errno` and `log`, as it does by
default, and kernel auditing must be enabled. Some audit configurations
suppress them.

## Verify

Find the PID of the postmaster and read its status:

```sh
kubectl exec cluster-example-1 -c postgres -- sh -c \
  'grep -E "NoNewPrivs|Seccomp" /proc/$(head -1 "$PGDATA/postmaster.pid")/status'
```

With `seccomp` or `seccomp-log`, the output shows `NoNewPrivs: 1`, `Seccomp: 2`
(filter mode), and, on Linux 5.9 or later, a `Seccomp_filters` count that is
two more than the number of filters that the container runtime installs.

With `mdwe`, `SHOW jit_provider;` run by a superuser returns
`disabled_by_mdwe`, and `SELECT pg_jit_available();` returns `false`. The
kernel does not show the MDWE setting in `/proc`. The instance manager log,
which lists the applied features, confirms it.

With `no-dumpable`, `ls -l /proc/1/environ` in the `postgres` container shows
`root` as the owner, and `cat /proc/1/environ` fails with "Permission denied".

With `landlock` or `landlock-exec`, `ls -l /controller/manager` shows a link to
`/controller/bin/manager`. With `landlock`, this query fails with "Permission
denied" when a superuser runs it:

```sql
SELECT pg_read_file('/var/run/secrets/kubernetes.io/serviceaccount/token');
```

## Roll out

1. Check the kernels of all the nodes that can run an instance Pod: Linux 6.3
   or later for `mdwe`, and `amd64` or `arm64` for `seccomp`. For the Landlock
   features, check that `/sys/kernel/security/lsm` contains `landlock` and
   that the ABI is high enough. Landlock ABI 7 or later gives audit records.
2. Before you enable `landlock` or `landlock-exec`, allow
   `/controller/bin/manager` in any exec allowlist on the nodes.
3. Enable `no-dumpable,seccomp-log` on a test cluster.
4. Exercise the cluster: connections, the extensions and procedural languages
   in use, replicas, backups, WAL archiving, failover and switchover, and
   recovery.
5. Review the audit records of the nodes for the PostgreSQL processes.
6. Switch to `no-dumpable,mdwe,seccomp` and repeat the tests.
7. Add the Landlock features and the port list, and repeat the tests. Look for
   "Permission denied" in the PostgreSQL log, and for `LANDLOCK_ACCESS` audit
   records.

## Troubleshooting

The Pod crash-loops after you enable instance hardening
:   Read the log of the instance manager, for example with
    `kubectl logs cluster-example-1 -c postgres`. The error names the cause:
    an unknown feature name, `seccomp` together with `seccomp-log`, a kernel
    older than 6.3 with `mdwe`, an unsupported architecture with `seccomp`,
    a kernel without Landlock or with an older Landlock ABI, or an invalid
    port list.

An extension or a command fails with "Operation not permitted" or "Permission denied"
:   Switch to `seccomp-log` and look for the audit record of the process. It
    names the system call. If there is no record and `mdwe` is on, the
    extension probably needs executable memory that it generates at run time.

An extension, a backup or WAL archiving fails with "Permission denied" on a path or a connection
:   With Landlock ABI 7, the `LANDLOCK_ACCESS` audit record names the path or
    the port. A path outside the table of [`landlock`](#landlock) needs a
    different location. A port must be in `CNPG_INSTANCE_HARDENING_TCP_CONNECT`.

PostgreSQL 18 does not start with `io_method = io_uring`
:   `seccomp` denies `io_uring`. Set `io_method` to `worker` or `sync`.

### Disable instance hardening

Remove the feature from the ConfigMap, or remove the variable, and restart the
instances. If you change the ConfigMap reference in `spec.envFrom`, the operator
starts a [rolling update](rolling_update.md). If you edit the ConfigMap in place,
the operator does not detect the change: run
`kubectl cnpg restart cluster-example`. See
[Environment variables](cluster_conf.md#environment-variables).

## Relation to other controls

- **Pod `seccompProfile`**: the runtime profile stays in force. `seccomp` adds
  restrictions on top of it, as described above.
- **AppArmor and SELinux**: complementary. The Landlock features restrict
  files, programs and ports for the whole PostgreSQL process tree with one
  set of rules, and need no profile on the node. A profile can give each
  program its own rules, can check executable memory mappings, and also
  covers processes outside the tree. The other features cover restrictions
  that such a profile cannot express.
- **JIT**: `mdwe` disables the LLVM JIT of PostgreSQL. The other features do
  not affect it.
