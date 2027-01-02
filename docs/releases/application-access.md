# Access to one application

You can now give somebody access to one application, not to the whole namespace. This page says why that matters, how to do it in the console, and how to check it.

## The problem

Many teams run several applications in one namespace. A grant on that namespace shows all of them.

The shop and the payment service both run in the namespace `apps`. Dana works on the shop and needs its logs. Before, Dana needed `view` on `apps`, and could then read the payment service's logs too.

Kubernetes cannot give access to only some of the pods in a namespace when their names change at each update. kubemg now makes that decision.

## The benefits

- **People see their own application only.** Other applications in the namespace do not appear in lists.
- **Logs without the rest.** A person can read logs without a terminal and without any right to change something.
- **Access can end by itself.** Choose 1 day, 7 days, 30 days or a date.
- **The same answer everywhere.** The console and `kubectl` use the same rules.
- **Everything is recorded.** The [audit trail](../audit/trail.md) names the application and the level.

## What each level can see

| | Logs only | Viewer |
| --- | --- | --- |
| Pods: name, status, containers, restarts, age | Yes | Yes |
| Pod logs: live, and from before the last restart | Yes | Yes |
| Pod details: image, labels, node, IP address | No | Yes |
| Deployments, StatefulSets, DaemonSets, ReplicaSets, Jobs, CronJobs | No | Yes |
| Services, Ingresses, autoscalers | No | Yes, with `kubectl` |
| Events of the application, without the message text | No | Yes, with `kubectl` |
| Environment values, commands, arguments, annotations | No | No |
| Secrets and ConfigMaps | No | No |
| Terminal, file copy, port-forward, any change | No | No |

## Use it in the console

You need to be an administrator, and the cluster must be connected through the agent.

### Create an application

1. Open **Admin → Applications** and choose **Create application**.
2. Choose the **Cluster** and the **Namespace**. kubemg lists what it finds there.
3. Tick the Helm releases that make up the application. You can also tick single objects under **Other objects**, or add a label under **By label**. Read [Access by label](../access/applications.md#access-by-label) first: anyone who can edit labels there can change who sees what.
4. Check the **Name**. It starts as the name of the first thing you ticked.
5. Choose **Create application**.

An item marked **Belongs to** is already in another application and cannot be ticked.

<figure markdown>
  ![The Create application form, with one Helm release ticked](../assets/screenshots/application-create.png)
  <figcaption>The release <code>shop</code> already belongs to another application, so it cannot be ticked.</figcaption>
</figure>

### Give access

The next window opens by itself. Later, use **Give access** or **Access** on the application's card.

1. Choose **Person** or **Group**, then the name.
2. Choose the **Level**. It starts on **Logs only** for a production cluster, and on **Viewer** for development and staging.
3. Choose when the access **Ends**, or leave **No end**.
4. Choose **Give access**.

If the person already has access on that cluster, the new level and end date replace the old ones.

<figure markdown>
  ![The access form, with person, level and end date](../assets/screenshots/application-access-sheet.png)
  <figcaption>Access is given for each cluster. Here the cluster is production, so the level starts on Logs only.</figcaption>
</figure>

### What the person sees

A person who has only application access starts on **My applications**. There is one card for each application and cluster. The card shows the level and how many pods are ready.

A person who also has access to a cluster finds **My applications** in the menu under their name.

Opening a card shows the pods. **Logs** opens the last 500 lines of a pod, and **Follow** shows new lines as they arrive. A Viewer also has a **Workloads** tab.

<figure markdown>
  ![The pods of one application, each with its status and a Logs button](../assets/screenshots/application-pods.png)
  <figcaption>Only the pods of this application are listed. The namespace holds others.</figcaption>
</figure>

<figure markdown>
  ![The log of one pod, with Follow, Reload and a filter](../assets/screenshots/application-log.png)
  <figcaption>The filter works on the lines that are already on the screen.</figcaption>
</figure>

### Remove access

1. Open **Admin → Applications** and choose **Access** on the card.
2. Choose the bin beside the person or group, then **Remove**.

The person's next call is refused at once. A log that is open ends within 30 seconds.

### Find what is in no application

Open the tab **Not in an application** and choose a cluster and a namespace. It lists the Helm releases and objects that belong to no application. Nobody can reach them through one.

## Use it with kubectl

The person needs the [kubemg command line](../access/cli.md).

```bash
kubemg login --server https://kubemg.example.com
kubemg update-kubeconfig
kubectl get pods
kubectl logs shop-web-7fb5664487-9bprd -f
```

`update-kubeconfig` sets the namespace when the applications are all in one. If they are in several, add `-n` to each `kubectl` command.

With **Logs only**, name the pod. `kubectl logs deployment/shop-web` needs Viewer.

## Check that it works

Use a test person with no other access, and a namespace with two Helm releases, `shop` and `pay`.

1. Create the application `Shop` from the release `shop`. Give `dana` **Logs only**.
2. Sign in as `dana`. Only the pods of `shop` are listed.
3. Run the commands below as `dana`.

| Command | Expected answer |
| --- | --- |
| `kubectl get pods` | Only pods of `shop` |
| `kubectl logs` with a pod of `shop` | The log |
| `kubectl logs` with a pod of `pay` | Refused: *does not exist, or is not part of an application you can open* |
| `kubectl get secrets` | Refused: *access to an application does not include secrets* |
| `kubectl delete pod` with a pod of `shop` | Refused: *access to an application only reads* |

Then remove the access. The next command answers *no access to this cluster*.

Other messages are explained in [Troubleshooting](../reference/troubleshooting.md#access-to-an-application).

## When you upgrade

Nobody gains or loses access through this feature until you create an application and give access to it. Agents do not need a new version. The details are under 0.18.0 in [Upgrading](../install/upgrading.md#upgrade-notes-by-release).

## Limits

**What a person can still see**

- **Log lines are not masked.** If an application prints a password, the person can read it.
- **Other access is not reduced.** An ordinary grant on the namespace wins, and shows everything that grant allows, except a [custom](../access/team-roles.md) grant. kubemg also cannot restrict another way into the cluster, such as a separate kubeconfig.
- **Helm's annotations decide what belongs to a release.** Anyone who can edit objects in the namespace can change them, and so change what an application covers.
- **A rough count can be guessed.** In a very large namespace, a person can estimate how many other objects there are, also by using selectors. They do not see names.
- **The cluster's own server address is visible** to `kubectl`.

**With a custom role**

- A [custom](../access/team-roles.md) member who also has an application in that namespace keeps both. What the team's Role allows is answered first and whole. What it refuses is answered by the application.

**What does not work**

- `kubectl get -w` and tools that watch, such as `k9s`. Run the command again instead.
- The `helm` command, because it reads Secrets.
- Terminals, port-forward, changes, metrics, AI assistants and machine accounts.
- Clusters registered for direct API access.
- Reading one pod, its log, or a list with a selector, when the namespace has more than about 20,000 objects of that kind. The call is refused.

**What belongs to an application**

- A thing belongs to one application or to none.
- A Helm release covers only the namespace it is installed in.
- A Helm release wins over a single object. If a release takes over an object you added by itself, the object no longer gives access.
- **Removing the last item on a cluster deletes all access there.** Adding the item back does not restore it.

The server's own log can name objects of any application. Give it only to people who may see them all.

The exact rules are in [Access to an application](../access/applications.md).
