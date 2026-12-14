# Crossplane Provider for SQL

A [Crossplane] provider for SQL.
A [Crossplane] provider for RDBMS schema management/manipulation. Note that
`provider-sql` orchestrates relational database servers by creating databases,
users, etc. It does not create server instances themselves. `provider-sql` can
be used in conjunction with other providers (e.g. provider-azure) to define a
composite resource that creates both an RDBMS server and a new database schema.

To reduce load on the managed databases and increase responsiveness with many
managed resources, this provider reconciles its managed resources every 10 minutes.

It currently supports **MySQL**, **PostgreSQL** and **MSSQL**.

## Install

Install the provider by using the following command after changing the image tag to the [latest release](https://marketplace.upbound.io/providers/crossplane-contrib/provider-sql/):

```bash
cat << EOF | kubectl apply -f -
apiVersion: pkg.crossplane.io/v1
kind: Provider
metadata:
  name: provider-sql
spec:
  package: xpkg.upbound.io/crossplane-contrib/provider-sql:v0.9.0
EOF
```

Alternatively, you can use Crossplane CLI:
```bash
up ctp provider install xpkg.upbound.io/crossplane-contrib/provider-sql:v0.9.0
```

Check the example:

- [Provider](./examples/provider.yaml)
- [deploymentRuntimeConfig](./examples/deploymentRuntimeConfig.yaml)


## Usage

1. Create a connection secret:

   To create provider-sql managed resources, you will first need a K8s secret
   with the connection details to an existing SQL server.

   This secret could either be [created automatically] by provisioning an SQL server
   with a Crossplane provider (e.g. a [CloudSQLInstance] with provider-gcp) or you can
   create for an existing server as follows:

   ```
   kubectl create secret generic db-conn \
     --from-literal=username=admin \
     --from-literal=password='t0ps3cr3t' \
     --from-literal=endpoint=my.sql-server.com \
     --from-literal=port=3306
   ```

2. Create managed resources for your SQL server flavor:

   - **MySQL**: `Database`, `Grant`, `User` (See [the examples](examples/mysql))
   - **PostgreSQL**: `Database`, `Grant`, `DefaultPrivileges`, `Extension`, `Role` (See [the examples](examples/postgresql))
   - **MSSQL**: `Database`, `Grant`, `User` (See [the examples](examples/mssql))

[crossplane]: https://crossplane.io
[cloudsqlinstance]: https://doc.crds.dev/github.com/crossplane/provider-gcp/database.gcp.crossplane.io/CloudSQLInstance/v1beta1@v0.18.0
[created automatically]: https://crossplane.io/docs/v1.5/concepts/managed-resources.html#connection-details

## Azure workload identity

The namespaced MSSQL and PostgreSQL APIs can authenticate the provider pod with
Microsoft Entra workload identity. Set `spec.credentials.source` on the
`ProviderConfig` or `ClusterProviderConfig` to `AzureWorkloadIdentity`. The
referenced connection secret then contains connection metadata instead of an
administrator password:

- MSSQL: `endpoint` and `port`.
- PostgreSQL: `endpoint`, `port`, and `username`, where `username` is the exact
  PostgreSQL role name of the provider's Entra administrator.

The provider Deployment must run with the Azure workload identity pod label and
a Kubernetes service account federated to the administrator managed identity.
For Azure SQL, that identity must be an Entra administrator or have delegated
`ALTER ANY USER` permission in the target database. For Azure Database for
PostgreSQL Flexible Server it must be an Entra administrator, and Entra
authentication must already be enabled on the server.

Azure SQL and PostgreSQL use different identifiers for service principals:

- MSSQL `User.spec.forProvider.azureEntra.clientId` is the managed identity's
  application/client ID.
- PostgreSQL `Role.spec.forProvider.azureEntra.objectId` is the Entra object ID
  of the managed identity's service principal.

Both resources verify the stored identifier and principal type during observe.
They refuse to adopt a same-named database principal with a different mapping.
See the complete [MSSQL](examples/namespaced/mssql/azure-entra.yaml) and
[PostgreSQL](examples/namespaced/postgresql/azure-entra.yaml) examples.

## Contributing

1. Fork the project and clone locally.
2. Create a branch with the changes.
3. Install go version 1.18.
4. Run `make` to initialize the "build". Make submodules used for CI/CD.
5. Run `make reviewable` to run code generation, linters, and tests.
6. Commit, push, and PR.

## Integration tests

Integration tests run against a local [kind](https://kind.sigs.k8s.io) cluster
with Crossplane, the provider, and the database servers deployed in it.

```console
make build
make e2e   # or: make test-integration
```

Options (pass as `make` variables, e.g. `make e2e ENGINE=postgresql`):

| Variable | Default | Description |
|---|---|---|
| `ENGINE` | `all` | Database engine suite to run: `all`, `mysql`, `postgresql` or `mssql`. |
| `skipcleanup` | `false` | `true` keeps the kind cluster and the provider after the run. The next run reuses the cluster (skips cluster and Crossplane setup) and redeploys the provider. |
| `QUICK_TEST` | unset | `true` stops after the provider is healthy, without running database tests. |
| `POSTGRES_VERSION` | `18` | PostgreSQL server image version. |
| `MARIADB_VERSION` | `12` | MariaDB server image tag. |
| `MSSQL_VERSION` | `2022-CU24-ubuntu-22.04` | MSSQL server image tag (`mcr.microsoft.com/mssql/server`). |
| `MSSQL_IMAGE` | `mcr.microsoft.com/mssql/server:${MSSQL_VERSION}` | Full MSSQL server image; overrides `MSSQL_VERSION`. |
| `KIND_NODE_IMAGE_TAG` | see `Makefile` | kind node image tag (Kubernetes version). |
| `KIND_CLUSTER_NAME` | `local-dev` | kind cluster name. |
| `CROSSPLANE_HELM_CHANNEL` | `stable` | Crossplane Helm chart channel. |
| `CROSSPLANE_HELM_CHART_VERSION` | latest in channel | Crossplane Helm chart version. |

A preserved cluster can hold leftover database resources from a failed run.
If the next run fails on them, delete the cluster:

```console
kind delete cluster --name <KIND_CLUSTER_NAME>
```

## Developing locally

**Pre-requisite:** A Kubernetes cluster with Crossplane installed

To run the `provider-helm` controller against your existing local cluster,
simply run:

```console
make run
```

Since the controller is running outside of the local cluster, you need to make
the API server accessible (on a separate terminal):

```console
sudo kubectl proxy --port=8081
```

Then we must prepare a `ProviderConfig` for the local cluster (assuming you are
using `kind` for local development):

```console
KUBECONFIG=$(kind get kubeconfig | sed -e 's|server:\s*.*$|server: http://localhost:8081|g')
kubectl -n crossplane-system create secret generic cluster-config --from-literal=kubeconfig="${KUBECONFIG}" 
kubectl apply -f examples/provider-config/provider-config-with-secret.yaml
```

Now you can create `Release` resources with this `ProviderConfig`, for example
[sample release.yaml](examples/sample/release.yaml).

```console
kubectl create -f examples/sample/release.yaml
```
