# Kubernetes (experimental)

[`deploy/kubernetes/goworker.yaml`](../deploy/kubernetes/goworker.yaml) runs one daemon in a cluster such as kind or k3s, on amd64 or arm64, with the [Docker](DOCKER.md) image. You use it through `kubectl exec`.

- **One pod.** The state is a SQLite database behind a lock, so the StatefulSet has one replica and one `ReadWriteOnce` volume. Delete the pod and a new one goes on with every task and approval.
- **One volume, at `/data`.** The state is in `/data/state`, which the daemon keeps private. Put repositories in `/data/repos`.
- **No privileges and no network listener.** It runs as UID 10001, fits the `restricted` Pod Security level, and mounts no service account token.

## Try it on kind

```sh
docker build -t goworker:local .
kind create cluster --name goworker
kind load docker-image goworker:local --name goworker
kubectl apply -f deploy/kubernetes/goworker.yaml
kubectl rollout status statefulset/goworker
```

Add a repository and run a simulated task:

```sh
kubectl exec goworker-0 -- git clone https://github.com/OWNER/REPO /data/repos/app
kubectl exec goworker-0 -- goworker init --dir /data/repos/app
kubectl exec goworker-0 -- goworker config apply /data/repos/app/goworker.yaml
echo '{"issue": "Describe the bug."}' | kubectl exec -i goworker-0 -- goworker submit fix-issue --project app --input -
kubectl exec goworker-0 -- goworker next
```

The check that `init` detected must exist in the image; if not, edit `goworker.yaml` on the volume.

The work stays on a branch of the repository on the volume. Bring it to your clone without credentials in the pod:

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

Sign in once with `kubectl exec -it goworker-0 -- claude`. Anyone who can run `kubectl exec` in the namespace, or read the volume, can use that sign-in. Give the agents `access: edit`, as in [any container](DOCKER.md#commands-inside-a-container).

## Not supported

The window or a command outside the cluster, one pod per task, several replicas, and a Helm chart.
