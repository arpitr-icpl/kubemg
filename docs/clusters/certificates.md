# Certificates

**Operate → Certificates** (`/fleet/certificates`) shows which [cert-manager](https://cert-manager.io/) certificates are close to expiry, across every cluster you may see. Each cluster is one line. Open the line to see its certificates, when each one ends and why it is listed.

!!! warning "cert-manager only"
    The page reads cert-manager's `Certificate` objects. A certificate that was created by hand, comes from a cloud load balancer, or is served by something outside the cluster does not appear. An empty page does not mean that nothing in the cluster expires.

kubemg reads the **status** of each `Certificate`. It never reads the Secret that holds the certificate, because the private key is in the same Secret.

## What is listed

Choose how far ahead to look: 7, 14, 30, 60 or 90 days.

| State | Meaning | Problem |
|---|---|---|
| **Expired** | The end date has passed | Yes |
| **Renewal late** | cert-manager planned to renew it, and that time has passed without a new certificate | Yes |
| **Not ready** | cert-manager says it is not ready, or nothing was ever issued. Its own message is shown | Yes |
| **Expiring soon** | It ends inside the window and no renewal is planned before that | Yes |
| **Renews by itself** | It ends inside the window and a renewal is planned first | No |

Most certificates renew a good while before they end, so a healthy one is inside a 30-day window in every cycle. It is listed as **Renews by itself** and is not counted as a problem.

A renewal is late once it is overdue by a quarter of the time that was left, and after 24 hours at most. cert-manager tries a failed renewal again after an hour, so one failed attempt does not show. Expiry and late renewal are worked out from the dates, so they still show when cert-manager itself has stopped.

## Unknown is not clear

| What you see | What it means |
|---|---|
| **None expiring** | Every certificate you may see was read, and none has a problem. |
| **No certificates** | cert-manager is there, and it manages no certificate that you may see. |
| **Unknown** | kubemg could not tell. The reason is under the word. |

The usual reasons for **Unknown**: cert-manager is not installed, the cluster did not answer, your role in the cluster may not read certificates, or there are more certificates than one read covers (2,000).

## Who sees what

Certificates are read **as you**. A namespace-scoped grant sees only the certificates in its namespaces, and the line says **Your namespaces only**.

cert-manager's Helm chart lets the built-in `view`, `edit` and `admin` roles read certificates, so no change to the kubemg agent is needed. If that was turned off (`global.rbac.aggregateClusterRoles: false`), the line says **Unknown** with the cluster's own refusal. To allow it again, turn the setting on, or add `cert-manager.io` `certificates` with `get`, `list` and `watch` to `kubemg-custom-resource-view` as described in [The agent](agent.md).

## Load on the clusters

Opening the page sends one request per cluster, six at a time. The page does not refresh by itself: choose **Refresh** to read again, or choose another window.
