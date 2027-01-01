# Permissions that stay in their namespace

Each role now counts only in the namespaces it was given for. This page says why that matters, where to see it, and how to check it on your own install.

## The problem

Somebody can hold several grants on one cluster: one of their own, and one from each group they are in. kubemg used to join them into a single grant with the **strongest role** over the **widest namespaces**.

Dana has `view` on the whole cluster. Dana's group has `edit` on `payments`.

| Place | What was granted | What Dana had before | What Dana has now |
| --- | --- | --- | --- |
| `payments` | `edit` | `edit` | `edit` |
| Every other namespace | `view` | **`edit`** | `view` |

Nobody had given Dana `edit` everywhere, and nothing on the screen said so.

## The benefits

- **Access is what you granted.** Adding somebody to a group no longer widens their other access.
- **Temporary access stays small.** A [just-in-time elevation](../access/jit.md) for one namespace is an elevation in that namespace only.
- **One rule everywhere.** The console, `kubectl`, Helm and machine accounts give the same answer.
- **Fewer half-finished Helm runs.** kubemg checks every write of a Helm run before the first one.
- **You can see who is affected.** A notice lists the people who have less access than before.

## See it in the console

| Page | What to look for |
| --- | --- |
| **Admin → Users**, then a person | Under **Reaches**, one line for each role, with its namespaces |
| **Admin → Users** or **Admin → Permissions** | The notice **Some people have less access now**, with **Show who**. It appears only when somebody is affected |
| **Admin → Machine accounts** | The same lines for each account |
| **Fleet**, signed in as that person | **Your access**, with each role and where it counts |

<figure markdown>
  ![The Users page with a notice that some people have less access now](../assets/screenshots/access-merge-notice.png)
  <figcaption>The notice appears only when somebody is affected. <strong>Show who</strong> lists the people.</figcaption>
</figure>

## Try it

Use a test person and a test cluster.

1. Open **Admin → Users**, choose **Add user** and create `dana`.
2. Open **Admin → Groups**, create `payments-team` and add `dana`.
3. Open **Admin → Permissions**. Under **Users**, give `dana` the role `view` on all namespaces.
4. Under **Groups**, give `payments-team` the role `edit` on the namespace `payments`.
5. Open **Admin → Users** and then `dana`. There are two lines: `view` on all namespaces, and `edit` on `payments`.
6. Go back to **Admin → Users** and choose **Show who**. `dana` is listed with *every other namespace: was edit, now view*.

With a connected cluster, sign in as `dana` and try a change in `payments` and in another namespace. The first is allowed and the second is refused.

## When you upgrade

Some people lose access they were never meant to have, from the moment the server starts. Read the notice first, and grant the wider access where it was intended. The full list is under 0.18.0 in [Upgrading](../install/upgrading.md#upgrade-notes-by-release).

## Limits

- **Directory rules are still joined.** Several single sign-on rules that match one person on one cluster are stored as one grant, and the notice does not show it. See [known limits](../access/model.md#known-limits).
- **`kubectl auth can-i` can answer `no`** for a write that would succeed, when the `edit` grant is for one namespace.
- **The notice does not list** somebody who only loses a team group in a namespace.

The exact rules are in [The access model](../access/model.md#effective-access).
