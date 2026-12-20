---
id: instance_hardening
sidebar_position: 105
title: Instance hardening
---

# Instance hardening
<!-- SPDX-License-Identifier: CC-BY-4.0 -->

Instance hardening is off by default. Enable it for one `Cluster` or set a
default for all clusters that the operator manages. The
[instance manager](instance_manager.md) can restrict access to its own process
and limit what PostgreSQL and its descendants can do. These Linux restrictions
supplement the [Pod security context](security.md#pod-and-container-security-contexts).

## Features

| Feature | Applies to | Effect | Requirements |
| --- | --- | --- | --- |
| `no-dumpable` | Instance manager (PID 1) | Other processes with the same user ID cannot read the memory, environment or file descriptors of the instance manager, and cannot attach a debugger to it. | None. |
| `mdwe` | PostgreSQL process tree | Memory cannot be writable and executable at the same time, and cannot become executable after its creation. Disables the LLVM JIT. | Linux 6.3 or later. |
| `seccomp` | PostgreSQL process tree | Denies a list of system calls, socket types and executable shared memory, on top of the seccomp profile of the container. | `amd64` or `arm64`. No `io_uring` I/O method. |
| `seccomp-log` | PostgreSQL process tree | Requests audit records for calls that `seccomp` would deny. The x32 ABI remains blocked. | `amd64` or `arm64`. Cannot be combined with `seccomp`. |

## Enable instance hardening

Set `INSTANCE_HARDENING` in the [operator configuration](operator_conf.md)
and restart the operator to load it. The `cnpg.io/instanceHardening` annotation
on a `Cluster` replaces that default. Both accept one preset or a
comma-separated list of features.

| Preset | Features |
| --- | --- |
| `off` or an empty string | None |
| `audit` | `no-dumpable,seccomp-log` |
| `baseline` | `no-dumpable,seccomp` |
| `strict` | `no-dumpable,mdwe,seccomp` |

Start with `audit` on one cluster. It protects the instance manager and
requests audit records for system calls that `seccomp` would deny:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: cluster-example
  annotations:
    cnpg.io/instanceHardening: "audit"
spec:
  instances: 3
  storage:
    size: 1Gi
```

An invalid default prevents the operator from starting. On cluster creation
or update, the webhook rejects unknown names, presets mixed with other names,
and lists that include both `seccomp` and `seccomp-log`.

The webhook and the Pod builder both reject `io_method = io_uring` with
`seccomp`. Before you enable `baseline` or `strict` across existing clusters,
set `io_method` to `worker` or `sync` on affected clusters. Alternatively,
override the default on those clusters with `"off"` or `"audit"`.

The operator passes the expanded list to `instance run` with
`--instance-hardening`. A change to the effective list triggers a
[rolling update](rolling_update.md) through normal PodSpec reconciliation.
Restart the Pods manually if the cluster has `cnpg.io/reconcilePodSpec: disabled`
or if older Pods lack the stored PodSpec annotation.
Reordering names, repeating them, adding spaces around them or switching to
an equivalent preset does not trigger a rollout. When disabled, the operator
omits the flag.

!!! Important
    PostgreSQL cannot start if any requested feature fails. Check every node
    that can host an instance Pod before you [roll out](#roll-out) a policy.

## How it works

The instance manager runs as PID 1 in the `postgres` container. At startup it
applies `no-dumpable` to itself if requested.

For PostgreSQL restrictions, the manager runs a hidden subcommand of its own
binary, `manager instance harden-exec`. This short-lived launcher applies
`mdwe` first, then the seccomp filters, and replaces itself with `postgres`.
If a restriction fails, the launcher reports the feature and exits before
PostgreSQL starts.

The restrictions survive `fork` and `execve`. All descendants of the postmaster
inherit them and cannot remove them. Examples include:

- backends and background workers,
- the WAL archiver and archive or restore commands, including pgBackRest and
  the instance manager binary when PostgreSQL invokes them,
- programs that a session starts, for example with `COPY ... PROGRAM` or
  through a procedural language that is not trusted.

The manager logs the requested features at startup and the process tree
features when it launches PostgreSQL. To confirm which features took effect,
check [status and metrics](#verify).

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
instance manager applies `no-dumpable` to itself again. A different list of
features applies to PostgreSQL only after PostgreSQL restarts.

## `no-dumpable`

The manager calls `prctl(PR_SET_DUMPABLE, 0)`. The kernel changes ownership
of sensitive `/proc/1` files to `root` and requires `CAP_SYS_PTRACE` for
`ptrace` access. Instance containers drop all capabilities by default.

As a result, other processes with the same user ID in the container, such as
PostgreSQL backends, programs that they start, and `kubectl exec` sessions,
cannot attach to the instance manager with `ptrace`, and cannot read
`/proc/1/mem`, `/proc/1/environ`, `/proc/1/maps`, `/proc/1/fd` and similar
files. The command line and the status of the process stay visible.

During an in-place upgrade, `execve` resets the flag. The new manager is
briefly dumpable until it clears the flag at startup.

Side effects:

- The instance manager does not write a core dump, and debuggers cannot attach
  to it.
- The instance manager cannot write its own `/proc/self/coredump_filter`. The
  launcher writes the filter that the `cnpg.io/coredumpFilter` annotation sets
  for PostgreSQL instead (see
  [PostgreSQL core dumps](troubleshooting.md#postgresql-core-dumps)). A change
  to the annotation takes effect when PostgreSQL restarts.

PostgreSQL still inherits the container environment and can read files
accessible to the shared user ID. `no-dumpable` produces no audit record.

## `mdwe`

The launcher calls `prctl(PR_SET_MDWE, PR_MDWE_REFUSE_EXEC_GAIN)`
(memory-deny-write-execute). From then on, the kernel refuses a memory mapping
that is writable and executable at the same time, and refuses to make an
existing mapping executable. The `mmap` or `mprotect` call fails with `EACCES`
("Permission denied").

On kernels before Linux 6.3, `prctl` fails with `EINVAL` and PostgreSQL
does not start.

The dynamic loader can still map executable files, so shared libraries load
as usual. Extensions and procedural languages that generate machine code at
run time may fail when they try to make that code executable.

To avoid query failures, the manager starts PostgreSQL with
`-c jit_provider=disabled_by_mdwe`. This provider does not exist, so PostgreSQL
runs queries without LLVM JIT and logs no error, even if `jit` shows `on`.
Sessions cannot change `jit_provider`.

`mdwe` leaves no audit record. It does not prevent:

- writable aliases of executable memory. Pair `mdwe` with `seccomp` to
  restrict anonymous and System V shared memory,
- executable mappings of files the process wrote itself,
- writes through `/proc/self/mem`.

Use `noexec` mounts and a security profile such as AppArmor or SELinux to
restrict file execution and access to `/proc`.

## `seccomp`

The launcher adds two filters to the container's
[seccomp profile](security.md#pod-and-container-security-contexts)
(`RuntimeDefault` unless configured otherwise). The kernel applies the most
restrictive result across all filters. Neither filter can relax the runtime
profile, and neither requires a profile file on the node.

To install a filter without `CAP_SYS_ADMIN`, the launcher sets `no_new_privs`.
CloudNativePG containers already run with `allowPrivilegeEscalation: false`,
which sets the same flag.

The first filter makes every system call of a non-native ABI, such as a 32-bit
call on a 64-bit kernel, fail with `ENOSYS` ("Function not implemented").

The second filter denies the following system calls with `EPERM`
("Operation not permitted"). It also checks socket and memory arguments.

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

The filter returns `EACCES` for the following operations, even when
`mdwe` is off:

- `mmap` of shared anonymous memory with `PROT_EXEC`,
- `shmat` with `SHM_EXEC`,
- `mremap` with an old size of 0, which creates a second mapping of shared
  memory.

With `baseline`, a process can still map shared anonymous memory as writable
and later call `mprotect` to add `PROT_EXEC`. To prevent existing mappings
from becoming executable, enable `mdwe` or use `strict`.

Requirements and limits:

- Both seccomp modes require `amd64` or `arm64`.
- For PostgreSQL 18 with `seccomp`, use `io_method = worker` or `sync`.
- The filters allow unlisted calls, subject to the runtime profile. They do
  not check the namespace flags of `clone` or `clone3`.

## `seccomp-log`

Use `seccomp-log` to identify calls your workload needs before you enable
`seccomp`. It requests an audit record instead of denying a matching call.
The runtime profile can still block the call.

One exception: on `amd64`, system calls of the x32 ABI fail with `ENOSYS` in
both modes.

## Denials

| Cause | Error in the failing operation | Kernel audit record |
| --- | --- | --- |
| `seccomp`: denied system call or socket | `EPERM`, "Operation not permitted" | `type=SECCOMP`, `code=0x50000` |
| `seccomp`: memory rule | `EACCES`, "Permission denied" | `type=SECCOMP`, `code=0x50000` |
| `seccomp`: non-native ABI | `ENOSYS`, "Function not implemented" | `type=SECCOMP`, `code=0x50000` |
| `seccomp-log` | None, the call proceeds | `type=SECCOMP`, `code=0x7ffc0000` |
| `mdwe` | `EACCES`, "Permission denied" | None |
| `no-dumpable` | `EACCES` or `EPERM` on `/proc/1` files and `ptrace` | None |

Check the PostgreSQL log for the failed operation. Look for seccomp audit
records on the node, in `/var/log/audit/audit.log` with `auditd` or in the
kernel log and journal under type 1326. For example:

```
type=SECCOMP msg=audit(...): ... pid=12345 comm="postgres" exe="/usr/lib/postgresql/17/bin/postgres" sig=0 arch=c000003e syscall=319 compat=0 ip=... code=0x50000
```

The record names the process and its PID on the node, not the Pod. Map the PID
to a container with the tools of the node's container runtime, or use a node
agent that does it for you. To translate the system call number, run
`ausyscall x86_64 319` or `scmp_sys_resolver -a x86_64 319` (here,
`memfd_create`).

Records depend on the configuration of the node: the kernel setting
`kernel.seccomp.actions_logged` must contain `errno` and `log`, as it does by
default, and kernel auditing must be enabled. Some audit configurations
suppress them.

## Verify

The instance endpoint `:9187/metrics` exposes one gauge per feature, including
disabled features. Each sample has value `1`. For example, to find configured
features that are not confirmed active, use this Prometheus query:

```promql
cnpg_instance_hardening_info{configured="true",active!="true"}
```

`configured` reflects the current Pod's command, not a future replacement Pod.
`active` is `true` or `false`, or `unknown` if the manager cannot confirm the
postmaster's launch record. During an online upgrade the manager passes the
original process ID, start time and features to its successor. An older manager may have
no record to pass. Restart PostgreSQL to apply the configured restrictions in
that case. `/pg/status` lists confirmed active features in `activeHardening`
and omits the field when the list is empty.

Find the PID of the postmaster and read its status:

```sh
kubectl exec cluster-example-1 -c postgres -- sh -c \
  'grep -E "NoNewPrivs|Seccomp" /proc/$(head -1 "$PGDATA/postmaster.pid")/status'
```

With `seccomp` or `seccomp-log`, the output shows `NoNewPrivs: 1`, `Seccomp: 2`
(filter mode), and, on Linux 5.9 or later, a `Seccomp_filters` count that is
two more than the number of filters that the container runtime installs.

With `mdwe`, `SHOW jit_provider;` returns `disabled_by_mdwe` for a
superuser, and `SELECT pg_jit_available();` returns `false`.
For the running postmaster, `cnpg_instance_hardening_info` and
`activeHardening` report the launch record the manager verified against
`postmaster.pid`. Neither queries the kernel for the current MDWE state.

With `no-dumpable`, `ls -l /proc/1/environ` in the `postgres` container shows
`root` as the owner, and `cat /proc/1/environ` fails with "Permission denied".

## Roll out
1. Check all eligible nodes. Both seccomp modes require `amd64` or `arm64`.
   `mdwe` requires Linux 6.3 or later.
2. Enable `audit` on a test cluster.
3. Exercise the cluster: connections, the extensions and procedural languages
   in use, replicas, backups, WAL archiving, failover and switchover, and
   recovery.
4. Review the audit records of the nodes for the PostgreSQL processes.
5. Switch to `baseline` or, if the workload can run without JIT, `strict`,
   and repeat the tests.

## Troubleshooting

The Pod crash-loops after you enable instance hardening
:   Check `kubectl logs cluster-example-1 -c postgres` for the failed
    feature. Check the node's kernel version for `mdwe` and its architecture
    for `seccomp`.

An extension or a command fails with "Operation not permitted" or "Permission denied"
:   Try `seccomp-log` instead of `seccomp` and check the node's audit records
    for the system call. If auditing works but no record appears, check
    whether `mdwe` blocks code that the extension generates at run time.

The webhook rejects `io_method = io_uring` on PostgreSQL 18
:   Use `worker` or `sync` with `seccomp`, or switch to `audit` or `off`.

### Disable instance hardening

Set `cnpg.io/instanceHardening` to `"off"` to disable hardening even when the
operator default enables it. Remove the annotation to inherit the default again.
