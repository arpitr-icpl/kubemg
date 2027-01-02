# Fleet health

**Operate → Fleet health** (`/fleet/health`) answers two questions for every cluster you may see: is a volume filling up, and is an alert firing. Each cluster is one line. Open the line to see which volumes and which alerts, with links to where you can act.

The page lists only clusters you hold a grant on, and inside each one only the namespaces that grant covers. A line read that way says **Your namespaces only**.

## Unknown is not healthy

| What you see | What it means |
|---|---|
| **2 volumes filling up**, **1 critical** | There is a problem. The line can be opened. |
| **None filling up**, **None firing** | The cluster's datasource was asked, it has data, and nothing is wrong. |
| **Unknown** | kubemg could not tell. The reason is under the word. |

A cluster counts as **Clear** only when both halves are clear. With one half unknown it counts as **Unknown**, even if the other half is fine.

The usual reasons for **Unknown**:

- No metrics or alerts [datasource](datasources.md) is registered, or it is turned off.
- The cluster or the datasource did not answer.
- The metrics datasource holds no volume usage at all. Kubernetes 1.34.0 and 1.34.1 never report it, because of [a bug fixed in 1.34.2](https://github.com/kubernetes/kubernetes/pull/133905).
- Alertmanager holds no alert at all. A Prometheus that is connected normally sends an always-firing `Watchdog` alert, so an empty Alertmanager may be one that nothing reports to. If yours has no such alert, add one.

    A namespace-scoped grant gets the same answer. The `Watchdog` itself is not shown.

## Volumes

Usage comes from the cluster's metrics datasource (`kubelet_volume_stats_*`). A volume is listed from **85%** used and is critical from **97%**. Both space and inodes are measured, and the fuller one is shown. "Used" is what is no longer available to the workload, so blocks the filesystem reserves count as used.

- Volumes that can only be mounted read-only (`ReadOnlyMany`) are left out, because they are often full on purpose.
- **3 of 12 bound claims report no usage** means the page cannot speak for those three. A claim that no running pod mounts reports nothing, and some storage drivers never report. This count needs kube-state-metrics.
- A line names the 20 fullest volumes and counts the rest.
- The page shows how full a volume is now. It does not predict when it will be full.

## Alerts

Alerts come from the cluster's Alertmanager. Critical and warning alerts make a line a problem. Alerts marked `info` and alerts that are silenced or inhibited are counted beside the answer and do not. An alert with a severity kubemg does not know counts as a warning.

An alert without a `namespace` label is about the cluster itself, and only a grant on the whole cluster sees it. This is the same rule as on [Cluster alerts](alerts.md#reading-what-is-firing).

!!! warning "One datasource, one cluster"
    Register a datasource that holds only that cluster's data. If several clusters share one central Prometheus, Thanos or Alertmanager, each of their lines shows the volumes and alerts of all of them, and a namespace grant on one cluster matches the same namespace name on the others.

## Load on the clusters

Opening the page sends one request per cluster, six at a time. Each request makes at most one metrics query and one Alertmanager read. The page does not refresh by itself: choose **Refresh** to read again. The lines are sorted, problems first, once every cluster has answered.
