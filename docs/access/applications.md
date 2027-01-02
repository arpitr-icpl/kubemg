# Access to an application

Application access lets somebody see one application in a namespace it shares with others. This page holds the rules. The steps in the console, with pictures, are in [Access to one application](../releases/application-access.md).

## What an application is

An application is a name and a list of items. Administrators keep it at **Admin → Applications**. Each item is on one cluster and in one namespace:

| Item | What it covers |
| --- | --- |
| Helm release | Everything the release made in the namespace it is installed in, and what those objects control |
| Single object | That object, and what it controls. For things Helm did not install, or that a release in another namespace made |
| Label | Every object in that one namespace that carries exactly this label, and what those objects control. See [Access by label](#access-by-label) |

- An item belongs to one application or to none.
- A release wins over a single object. An object that a release in the same namespace owns cannot be added by itself. If a release takes over an object later, the object item stops giving access.
- An object that something else controls cannot be added. kubemg names the owner to add instead.
- Only clusters connected through the agent can hold applications.
- The console finds releases by the records Helm keeps in Secrets, which is Helm's default. It reads the names, never the contents. A release stored another way is not listed.

## How kubemg decides what belongs

For each object kubemg follows the owner upward: from a pod to its ReplicaSet, then to its Deployment, or to an operator's own resource. The object at the top must carry Helm's annotations `meta.helm.sh/release-name` and `meta.helm.sh/release-namespace`, be the single object you added, or carry a label you added.

- **Labels count only where you add one.** Without a label item, kubemg does not look at labels at all. With one, it looks only at the object at the top. The labels of a pod that something controls say nothing.
- **No clear answer means refused.** This covers an owner that is missing or cannot be read, and a chain of more than eight owners.
- **Annotations are trusted.** Anyone who can edit objects in the namespace can change them, and so change what an application covers.

## Access by label

A label item is one `key=value` in one namespace, for example `app.kubernetes.io/part-of=shop`. Use it when an application is made of many objects that no single Helm release covers, and new ones should join by themselves.

!!! danger "Whoever can edit labels decides who sees what"
    Anyone who can create objects in the namespace, or edit their labels, can change what a label item covers. That includes CI pipelines, operators and everybody with an `edit` grant there. By adding the label to an object they show its logs to everybody who has the application. By removing it they hide the object. kubemg is not asked and the application does not change, so nothing about it appears under `application-targets` in the audit trail.

    Use a Helm release or a single object where that is not acceptable. Use a label only where you trust everybody who can write in the namespace.

The limits on a label item:

- **Exact matches only.** Key and value are compared as written, upper and lower case included. There are no wildcards, no lists of values, no `!=`, and no label without a value.
- **One namespace.** There is no way to write a label item for a whole cluster. An object that belongs to no namespace is never matched.
- **The object at the top must carry it.** That is the Deployment, StatefulSet, CronJob or operator's resource, not its pods. Labels under `spec.template` do not count. A Service or an Ingress is an object at the top itself and needs the label too.
- **A label gives way.** An object whose Helm release or name is an item of another application belongs to that application only.
- **Two labels cancel out.** An object that matches label items of two applications belongs to neither, also for a person who has both. To settle it, add the object or its release to one of them.
- **Unclear Helm annotations still refuse.** An object with only one of Helm's two annotations is nobody's.

**Check** in the form lists what the label matches at that moment, and what another application already has. It cannot show what will carry the label tomorrow. A label that is added or removed counts within about 5 seconds, and an open log ends within 30. For that, kubemg reads the object at the top again every 10 seconds while the log is open. If it cannot, the log ends.

## Who has access, and how much

Access is given to a person or a group, on one cluster, at one level, with an optional end. The levels are compared in [What each level can see](../releases/application-access.md#what-each-level-can-see).

- **Ordinary grants come first.** Where a [cluster grant](model.md#cluster-grants) covers a call, it decides, and application access is not used. Application access never reduces it.
- **The strongest level counts** when somebody has access both directly and through a group.
- **The cluster's own rules still apply.** kubemg makes the call as that person with the `kubemg:view` role and no team group.
- **[Guardrails](guardrails.md) and the rate limit apply** as for any call.
- **An end or a removal counts at the next call.** A log that is open ends within 30 seconds.
- **Removing an application's last item on a cluster deletes the access there.** Adding it back does not restore it. Each access that ended is in the audit trail.
- **A machine account and an AI assistant cannot use it**, even when the account's group has it.

## What is hidden

kubemg does not pass on the cluster's answer. It builds a new one from a fixed list of fields, so a field that Kubernetes adds later stays hidden.

Never shown at any level: environment values, commands, arguments, probe settings, annotations, event messages, Secrets and ConfigMaps. A Viewer sees the names of the Secrets an Ingress uses for TLS, but not their contents.

An object of another application and an object that does not exist get the same answer.

Not hidden:

- **Log lines.** They are sent as the application wrote them.
- **The cluster's own server address and the kinds it serves.** `kubectl` reads them before its first call.
- **A rough count.** In a very large namespace, the way a list is split into pages lets a person estimate how many other objects there are, also with a selector.

## Large namespaces

A list without a selector is sent in pages, and an empty page is not always the end. Opening one object, reading a log, or using a selector first reads everything of that kind in the namespace. Past about 20,000 objects that read is refused. The limit is lower when the objects are very large.

## See also

- [In the audit trail](../audit/trail.md#application-access)
- [Messages a person may see](../reference/troubleshooting.md#access-to-an-application)
- [REST API](../dev/api.md#applications)
