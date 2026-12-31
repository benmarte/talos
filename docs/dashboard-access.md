# One dashboard, with sign-in

The dashboard has one port, `127.0.0.1:7410` unless `--port` or `dashboard.port` says otherwise. It never
listens on another interface. Who somebody is depends on the address they used:

| Address in the browser | Who | How they get in |
| --- | --- | --- |
| `http://127.0.0.1:7410`, `http://localhost:7410` | The operator of this machine | The private link that `talos ui` opens |
| The one https name of `talos access` | Visitors, viewers and admins | An account, or nothing for the public page |
| Any other name | Nobody | Refused |

A dashboard that nobody ran `talos access setup` on works as before: this machine only, no accounts.

| | Public page | Private projects and logs | Run history | Stop, settings, people |
| --- | --- | --- | --- | --- |
| Visitor | Shared projects only | No | No | No |
| Viewer | Yes | The projects they were given | Of those projects | No |
| Admin | Yes | All | All | Yes |
| Operator, on this machine | Preview | All | All | Yes |

## Set it up

```
talos access setup https://talos.example.com --admin ann
```

It asks for the first admin's password on the terminal, hidden. Nothing becomes public. Then let your tunnel or
proxy bring that name to `http://127.0.0.1:7410`. It must use https outside and pass the `Host` on unchanged. Do
not forward a port of your router, and do not point it at another address. `talos tunnel setup` does the same for
Cloudflare Tunnel, with Cloudflare Access in front.

Sign in at the new address, then add a passkey or an authenticator app under **Your account**.

To try it on this machine without a tunnel, use `http://talos.localhost:7410` as the address.

## People

**Users & access**, beside the global settings, or on the machine:

```
talos access add sam.lee --projects acme/shop,acme/api
talos access add rosa.diaz --projects all
talos access add kim --role admin
talos access projects sam.lee all
talos access role sam.lee admin
talos access disable sam.lee
talos access remove sam.lee
talos access reset ann
```

Nobody can sign up. `add` and `reset` give a link that works once, for a day, and only for the role and projects
it was made for. Nobody gets an email: pass the link on yourself. `reset` on the machine is also the way back in
for an admin who lost the password or the second factor. The last admin who can sign in cannot be removed,
disabled or made a viewer.

Another role, other projects, a new password, disabling and deleting sign the person out everywhere, open pages
and streams included.

An open page notices the end of its sign-in within about 5 seconds, or a minute in a tab that nobody looks at. It
takes away what it shows and becomes the sign-in, or the public page. A tab that comes back shows nothing until the
server has answered. A server that does not answer is another matter: the page stays and says that it is not updating.

## What everybody may see

Two steps, both yours: the public page has to be on, and a project has to be shared.

```
talos access public allow acme/shop --name "Acme Shop"
talos access public allow acme/docs --stages
talos access public on
```

Visitors see the name, Working or Idle, and the merges of the last seven days. With `--stages` they also see how
many changes are in progress and how far they are. Never issues, titles, logs, costs, settings, links or paths, and
no number that counts a project you did not share. A project's own files have no say, and one that calls itself by
a shared name from another folder is not shown. **Preview** shows the page before you turn it on.

## A sign-in service in front

```
talos access trust cloudflare --team TEAM --aud TAG
talos access add sam.lee --projects all --email sam@example.com
```

Now every request needs Cloudflare's signed assertion, the public page too, and its email has to belong to an
account. With `--optional`, people can also sign in here. `talos access trust issuer` is for another service that
passes a signed token in a header. A name, address or email in any other header means nothing.

`talos access client-header CF-Connecting-IP` also counts wrong sign-ins by address. Use it only if your proxy sets
that header itself.

## Move off the older second port

`dashboard.remote` still opens its read-only port until you finish these steps:

```
talos access migrate              # accounts and the address; the tunnel is not touched
talos access migrate --switch     # points the tunnel at the one port, and checks it
talos access migrate --back       # the older port again, at any step
talos access migrate --finish     # takes dashboard.remote out and keeps a private copy
```

With another edge than Cloudflare Tunnel, `migrate` says what to change there. The people on the old list become
viewers of all projects.

## Take it back

`talos access public off` closes the public page. `talos access url off` closes the address, signs everybody out
and keeps the accounts.

## Where it is kept

In `~/.talos/access/`, readable by you alone. It is in no settings file, export, saved page or repository. Back it
up yourself if you want to, as you would a password file. Programs that run as you can read it, agents included.
