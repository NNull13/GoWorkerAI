# Kubernetes (experimental)

[`deploy/kubernetes/goworker.yaml`](../deploy/kubernetes/goworker.yaml) runs one GoWorkerAI daemon in a cluster with plain manifests: no Helm chart and no operator. It fits a single-node cluster such as kind or k3s, on amd64 or arm64. Read [Docker](DOCKER.md) first: the pod runs the same image.

## What the manifest does

- **One replica.** The daemon keeps its state in SQLite behind a lock file and answers only on the Unix socket in its state directory, so a second replica could not share it. The StatefulSet has exactly one pod and one `ReadWriteOnce` volume.
- **State and repositories on the volume.** The volume is mounted at `/data`. The state directory is `/data/state`, which the daemon creates with mode 0700; keep repositories under `/data/repos`. `fsGroup` makes the volume root group-writable, and the daemon refuses a state directory that others can read, which is why the state is a subdirectory and not the volume root.
- **No privileges.** The pod runs as UID 10001 with no Linux capabilities, no privilege escalation and the default seccomp profile, which the `restricted` Pod Security level accepts. It mounts no service account token.
- **Probes run the CLI.** `goworker status` inside the container checks that the daemon answers on its socket.
- **No network listener.** Use the daemon with `kubectl exec`.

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
kubectl exec goworker-0 -- goworker config apply /data/repos/app/goworker.yaml --expect none --yes
kubectl exec goworker-0 -- sh -c 'printf "{\"issue\":\"Fix the reported issue.\"}" > /tmp/request.json'
kubectl exec goworker-0 -- goworker submit fix-issue --project app --input /tmp/request.json
kubectl exec goworker-0 -- goworker next
```

The generated manifest uses the `fake` agent and the check that `init` detected, which must exist in the image; edit `goworker.yaml` in the volume if it does not. Deleting the pod (`kubectl delete pod goworker-0`) brings up a new one on the same volume, with every task and approval kept.

A task's work stays on a branch of the repository in the volume. Bring it to your own clone through `kubectl exec`, without credentials in the pod:

```sh
git -c protocol.ext.allow=always fetch "ext::kubectl exec -i goworker-0 -- %S /data/repos/app" goworker/t_0001:goworker/t_0001
```

## Agents

Use an image with the agent CLI, such as the [Claude Code example](DOCKER.md#agent-cli-example), and keep its sign-in on the volume. For Claude Code, set that image in the manifest and add a second mount of the same volume:

```yaml
          volumeMounts:
            - name: data
              mountPath: /data
            - name: data
              mountPath: /home/goworker/.claude
              subPath: claude
```

Then sign in once with `kubectl exec -it goworker-0 -- claude`. Anyone who can run `kubectl exec` in the namespace, or read the volume, can use that sign-in.

Give the agents `access: edit`. Their command sandboxes need user namespaces, which this pod does not have, so `edit_and_run` steps fail; see [Commands inside a container](DOCKER.md#commands-inside-a-container).

## Limits

- Experimental. One daemon per cluster volume, used through `kubectl exec`.
- Reaching the daemon from the desktop app or a CLI outside the cluster, one pod per task, several replicas and a Helm chart are not supported.
