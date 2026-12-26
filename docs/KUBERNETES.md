# Kubernetes (experimental)

[`deploy/kubernetes/goworker.yaml`](../deploy/kubernetes/goworker.yaml) runs one daemon in a cluster such as kind or k3s, with the [Docker](DOCKER.md) image. You use it through `kubectl exec`. CI tests it on kind with amd64.

- **One pod.** The state is a SQLite database behind a lock. So the StatefulSet has one replica and one `ReadWriteOnce` volume. When you delete the pod, a new one goes on with every task and approval.
- **One volume, at `/data`.** The state is in `/data/state`. The daemon creates it with mode `0700`. Put repositories in `/data/repos`.
- **No privileges and no network listener.** The pod runs as UID 10001 and fits the `restricted` Pod Security level. It mounts no service account token.
- **Whoever can `kubectl exec` is the operator.** The command runs as the daemon's user and reads `operator.token` on the volume. Limit who can exec in the namespace or read the volume.

## Try it on kind

```sh
docker build -t goworker:local .
kind create cluster --name goworker
kind load docker-image goworker:local --name goworker
kubectl apply -f deploy/kubernetes/goworker.yaml
kubectl rollout status statefulset/goworker
```

Add a repository and run a simulated task. The last two commands wait for the approval and give it:

```sh
kubectl exec goworker-0 -- git clone https://github.com/OWNER/REPO /data/repos/app
kubectl exec goworker-0 -- goworker init --dir /data/repos/app
kubectl exec goworker-0 -- goworker config apply /data/repos/app/goworker.yaml
echo '{"issue": "Describe the bug."}' | kubectl exec -i goworker-0 -- goworker submit fix-issue --project app --input -
kubectl exec goworker-0 -- goworker wait TASK --until attention
kubectl exec -it goworker-0 -- goworker approve TASK
```

`submit` prints the ID to use for `TASK`.

The check that `init` detected must exist in the image. If it does not, edit `goworker.yaml` on the volume.

When the task succeeds, its work stays on the branch `goworker/TASK` of the repository on the volume. Bring it to your clone without credentials in the pod:

```sh
git -c protocol.ext.allow=always fetch "ext::kubectl exec -i goworker-0 -- %S /data/repos/app" goworker/TASK:goworker/TASK
```

## Agents

Use an image with the agent CLI, such as the one for [Claude Code](DOCKER.md#agents), and keep its sign-in on the volume with a second mount:

```yaml
          volumeMounts:
            - name: data
              mountPath: /data
            - name: data
              mountPath: /home/goworker/.claude
              subPath: claude
```

Sign in once with `kubectl exec -it goworker-0 -- claude`. Anyone who can run `kubectl exec` in the namespace, or read the volume, can use that sign-in.

Give the agents `access: edit`, as in [any container](DOCKER.md#commands-inside-a-container). That section also says what `edit_and_run` and Codex need.

## Not supported

- The window or the command outside the cluster.
- One pod per task.
- Several replicas.
- A Helm chart.
