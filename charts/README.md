# cloudnative-pg Helm Chart

## Makefile Targets

| Target | Description |
|--------|-------------|
| `update-crds` | Sync CRDs from `config/helm` into the chart |
| `inject-tags` | Set image repo/tag in values.yaml |
| `push-charts` | Version and push chart to OCI registry |
| `lint` | Validate chart |
| `template` | Render chart templates |

## Local Testing

```bash
make inject-tags IMAGE=ghcr.io/xataio/xata-cnpg/cloudnative-pg TAG=local
make lint
make template
helm install cloudnative-pg ./cloudnative-pg -n cnpg-system --create-namespace
```

## Registry

CI pushes each chart to three registries:

- `oci://ghcr.io/clickhouse/xata-cnpg/charts`, for the Xata cells. infra-new pins this path, and `sync-charts.yml` reports it to the infra-new deploy workflow, which bumps only a pin with the same path. The chart names the Xata ECR image, `390402546598.dkr.ecr.us-east-1.amazonaws.com/cloudnative-pg`. GKE and AKS cells must rewrite that name to their own registry.
- `oci://ghcr.io/xataio/xata-cnpg/charts`, the same chart in the xataio org.
- `oci://609927696493.dkr.ecr.us-west-2.amazonaws.com/helm`, for ClickHouse clusters. The chart names the ClickHouse ECR image, `609927696493.dkr.ecr.us-west-2.amazonaws.com/xata-cnpg/cloudnative-pg`, because a ClickHouse cluster cannot read the Xata ECR. The chart is published there as `xata-cnpg-cloudnative-pg`, the flat `helm/<project>-<component>` form that ClickHouse uses. `CHART_PUBLISH_NAME` sets that name, and `nameOverride` keeps the resource names at `cloudnative-pg`.

## CRDs

CRDs are wrapped with `{{- if .Values.crds.create }}` so users can skip CRD installation by setting `crds.create: false` in values.yaml. This is useful when:
- CRDs already exist from another installation
- CRDs are managed separately (e.g., via GitOps)

The `update-crds` target regenerates CRDs from `config/helm` and adds this wrapper automatically, matching [upstream's release process](https://github.com/cloudnative-pg/charts/blob/main/RELEASE.md).
