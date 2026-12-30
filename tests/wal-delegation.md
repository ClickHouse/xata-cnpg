# Test pgBackRest WAL delegation

Run `go test -race ./pkg/pgbackrest ./pkg/management/walbroker ./pkg/management/walrpc ./pkg/management/postgres/webserver ./pkg/management/upgrade` as a regular user. The runner fixture starts real child processes with synthetic cloud settings. It checks the environment for each command, including the TLS server. Availability checks only inspect the executable.

The replacement test needs a disposable Linux container with an empty `/controller` and `/var/lib/postgresql/wal`, plus a free loopback port 8010. From the repository root:

```sh
docker run --rm -v "$PWD:/src:ro" -w /src -e CNPG_WAL_INTEGRATION=1 golang:1.26.12 sh -ec '
  mkdir -p /controller /var/lib/postgresql/wal
  go test -race -buildvcs=false -count=1 -v -run "^Test(WALManagerReplacement|FencedPartialArchive)$" ./pkg/management/postgres/webserver
'
```

The replacement test binds the actual manager port, installs a source plan, replays WAL through the managed volume link and checks missing history. It then replaces the server twice and checks the destination role, the unchanged config and a rewind fetch. A fixture stands in for pgBackRest. The test replaces Go state rather than calling `exec`. The fenced-primary test invokes the remote handler and checks that the manager removes the partial link on success and failure.

The client trusts the process bound to `127.0.0.1:8010`, including during manager replacement. Loopback does not authenticate the listener. In deployments with pg-guard, `on_bind` rule 407 reserves that port against binds from PostgreSQL descendants.

Before rollout, use a disposable PostgreSQL cluster and real repositories. Test synchronous and asynchronous archive, base restore with a different source role, promotion, former-primary drain and rewind. Interrupt initial replay and verify that exit 126 stops recovery on each supported major. Verify recovered rows, archived files and the running manager version across a live upgrade. Check projected credentials after rotation and inspect the async spool and orphan processes.
