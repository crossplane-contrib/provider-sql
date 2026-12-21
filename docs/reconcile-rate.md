# Reconcile rate and concurrency

Two provider flags control how hard provider-sql works the database servers and the Kubernetes API server.

`--max-reconcile-rate` (default `10`) caps reconciles per second across all managed resource controllers,
with bursts of up to 10 times that rate.
Each reconcile waits for its turn before it runs, so a burst after a restart or a large apply is spread out.
A resource that keeps failing, for example because its ProviderConfig has a wrong password,
still backs off exponentially, up to 60s between retries.
Every retry is a database login, so this keeps a handful of broken resources from tripping a failed-login lockout.

`--max-concurrent-reconciles` (default `10`) sets how many resources each controller reconciles at the same time.
A reconcile waiting for its turn counts toward that limit.

The provider refuses to start if either value is 0 or less.

Set them through a `DeploymentRuntimeConfig`:

```yaml
apiVersion: pkg.crossplane.io/v1beta1
kind: DeploymentRuntimeConfig
metadata:
  name: provider-sql
spec:
  deploymentTemplate:
    spec:
      selector: {}
      template:
        spec:
          containers:
            - name: package-runtime
              args:
                - --max-reconcile-rate=5
                - --max-concurrent-reconciles=20
```

Lower `--max-reconcile-rate` to protect a small database server.
Raise `--max-concurrent-reconciles` when reconciles are slow, for example against a remote server,
and the rate limit is not what holds them back.
