# How abgen works, and why

abgen is a control panel for all of your projects: see them and their state,
start new ones, work on them with an agent in a container, preview them, put them
online, and tidy up. It runs only on your own PC.

This page keeps the decisions that the code alone doesn't explain.

## What it is, and isn't

- **One Go program** serves the panel on `127.0.0.1`. The page is plain HTML, CSS
  and JavaScript without a build step. The standard library comes first.
- **There is no installer.** You download one file and start it, and the panel's
  own page gets what is missing. An installer would need the same page.
- **Kept out on purpose:** a gateway for models, a proxy, counting what is spent,
  a Git server, a board for tasks.

## Isolation

It protects against an agent's mistakes, not against hostile code.

- **A container sees** the project's folder at its normal path, a home folder of
  its own, and a folder for its downloads. It doesn't see other projects,
  `~/.ssh`, `~/.config`, the browser's data or Podman's socket.
- **Limits to know about:** it reaches the internet and the home network, and an
  agent can read the key that it runs with.
- **The PC's own services stay out of reach** only with pasta's options
  `--map-guest-addr none` and `--outbound-if4`. Without the second one, whatever
  listens on all addresses could be reached through the addresses that the PC has
  for other containers. The PC's hosts file isn't copied in either.
- **Downloads aren't shared** between projects. Cargo's settings and the programs
  that `npx` starts are among them, so one project could change what runs in
  another.
- **SELinux** keeps containers out of your files, unless the files get another
  label. abgen switches that off for its containers (`label=disable`) instead of
  relabelling your projects.
- **Settings are filtered.** Your theme, model, skills and plugins come along.
  `env`, hooks, permissions and MCP servers don't: they can hold keys, or start
  programs. Plugins that need an MCP server stay outside too. Hindsight is the
  one exception: see "Memory".
- **Claude still asks for permission.** Only its own sandbox for commands is off,
  because the container does that job.
- **The list of projects is read-only inside,** and isn't kept in the projects:
  some repos are public, and an agent could change a file that is kept there.
- **One image for all** (Debian 13) has Node, Go, Rust, Python, LaTeX and tmux.
  That makes it large, about 5 GB, and simple. LaTeX has the languages of Europe
  that use Latin letters.
- **Memory** is limited only where the system lets a normal user do that.
  Elsewhere, containers are the first to be ended when memory runs out.
- After the PC changes to another network connection, open projects have to be
  stopped and opened again.

## The panel

- **Other websites can't use it.** Every request needs the panel's own `Host`. A
  change also needs its own `Origin` and a header that no other site can send. A
  terminal's connection checks the `Origin` too, and no other site can show the
  panel in a frame.
- **Previews** are at `p<port>.abgen.localhost`, passed on by the panel. For the
  browser that is the same site, so logins work in a preview, but another origin,
  so a preview can't read or change anything of the panel's.
- **A preview says where it is.** Another origin can't be asked for its address, so
  the panel adds a small script to pages that it passes on into its own frame. It
  reports the path, and goes back, on or elsewhere when the panel says so. A tab
  of its own gets the page unchanged.
- **What a preview may do** is said by a header that the panel adds, not by the
  frame: a page may do everything except take the panel's place. In a frame with
  such a limit, browsers show no PDF.
- **Other ports of a container** are at `p<port>-<other>.abgen.localhost`. Podman
  can't publish a port later, so every container has one more, with a small program
  behind it, `gate`. It hears a number first, and is then a connection to that port
  inside. An HTTP request isn't a number, so a website gets nothing from it.
- **A link never opens a project.** Only a click or a key in the panel does.
- **A control shows only when it works.**
- **When the PC runs git for a project,** it uses a copy of the project's settings,
  branches and index, which `internal/gitsafe` makes. An agent can change `.git`
  at any moment, so a check of the original would be worth nothing a second
  later. Git writes only into the copy. What the project should keep, such as the
  first commit, is written into it without git, and never through a link that
  leads out of its folder. With hooks, or settings that could start a program,
  the list says "Git not checked": the copy leaves them out, and something that
  belongs to a push might be missing then.

## Agents

- **Claude Code logs in by itself,** once in each project. Anthropic doesn't let
  an app collect or keep other people's Claude logins, but everybody may log in
  to the unmodified Claude Code. The tab asks `claude auth status`, and runs
  `claude auth login` if there is none. The login stays in the project's home
  folder, and is removed before a deleted project goes to the trash.
- **A token that you made yourself** with `claude setup-token` counts for all
  projects if you put it into `~/.config/abgen/claude-token`. The page neither
  asks for one nor takes one.
- **`ANTHROPIC_API_KEY` is never set.** It would win over the subscription, and
  cost money.
- **DeepSeek** works in the same Claude Code, with the variables that DeepSeek
  [describes](https://api-docs.deepseek.com/quick_start/agent_integrations/claude_code).
  It has a settings folder of its own, `~/.claude-deepseek`, so that neither side
  sees the other's login and conversations. On another machine there is only your
  usual Claude: DeepSeek's key stays on this PC.
- **Keys** come in on standard input when an agent starts, so that
  `podman inspect` and the list of processes don't show them. They go to
  `/opt/abgen/claude` only, not to a program of that name in the project.
- **What an agent is doing** comes from Claude's hooks. They write one word into a
  file: "asking", "waiting" (it's your turn) or "working". Claude has no signal for
  "the permission was given". After a long command was allowed, its tab shows a
  question until the command ends.
- **Helpers don't count as work.** Claude's own helpers go on after its turn has
  ended, and call the same hooks. Only their questions change the dot. Otherwise
  it would turn for good, because nothing comes after them.
- **Servers of an agent** run with `preview COMMAND`, in the preview's own tmux.
  Started in the agent's shell, they would end with it. The command is kept in
  the project's home, and says whether the panel can show what answers: many
  servers refuse host names other than `localhost`.
- **A tab is a folder,** `~/.abgen/tabs/claude-2`, in the project's home. A hook
  keeps each Claude's conversation there, so that each goes on with its own.
- **Claude's first screens** are skipped with `hasCompletedOnboarding`, which
  isn't documented. If that stops working, they come back once per project.
- **Lines and blocks in the terminal** come from a small font of our own.
  xterm.js can draw them itself only with WebGL, which some browsers switch off.

## Memory

- **It is Hindsight's, and stays outside.** Its server runs on the PC or
  elsewhere. Inside is a copy of its plugin, with the same hooks and tools that the
  owner's own Claude Code has.
- **One memory for each project,** with the name that Hindsight gives it outside.
  So what was learned in the container counts outside, and the other way round.
- **A relay in the panel** is the only way there, one for each open project. It lets
  through what the plugin asks for below that project's own memory, and nothing
  else: not the list of all memories, not another one, no deleting. pasta's `-T`
  makes its port the only one of the PC that the container reaches.
- **The owner's settings** for Hindsight count inside, except those that say where
  its server is, what the key is, or are about other projects. The relay adds the
  key, so it never enters a container.
- **Only settings that the plugin knows** are passed on. What a page is made from
  has to be the same on both sides, or each would have all of them made anew.
- **If its server isn't running,** the relay starts it as the plugin does, and lets
  the first question wait. Without an answer, the agent works without a memory.
- **After an update of the panel,** the relays listen on the same ports again: they
  are written on the containers.

## New projects

- **One name** for the folder, the repo, the Worker and the address. It is
  checked against all four before anything is made.
- **Trouble with GitHub or the connection never stops a project.** The page says
  what is missing.
- **The first message to Claude** is your idea, and: ask first if something
  important is open, then make a first version.
- **Without a domain,** a site gets a free address at `workers.dev`.

## Deploying

- **It says first what will happen:** the Worker, its addresses, the commit and
  the steps. Your yes counts for exactly that. If something changes before the
  upload, it stops and asks to look again.
- **Warnings need a tick each.** Without somebody at a terminal, wrangler
  silently takes an address from another Worker or DNS record, and drops domains
  that aren't in the settings any more. abgen looks for both itself.
- **Tests and build** run in the project's container without any key.
- **What goes online is what you saw.** If something was committed during the
  tests, it stops. Changes that aren't committed do go online, and the version's
  name at Cloudflare says so.
- **The upload** runs in a container of its own, with abgen's version of
  wrangler. The project's folder is an overlay there that is thrown away. The
  settings are compared once more with the ones that were shown.
- **The Cloudflare token never enters a container.** wrangler talks to a small
  relay in the panel, with a pass that is good for this one upload, and the relay
  puts the token in. wrangler follows links, so a link to its own environment
  could otherwise publish the token as a file of the site.
- **Files that must not be public stop it,** such as `.git`, `.env*` and private
  keys in the folder of static files, and links that lead out of the project.
- **A new address** is looked up at the zone's own servers. If the PC were asked
  too early, it would remember for half an hour that it isn't there.
- **Limits:** no way back to an older version, no Pages projects, no
  `cloudflare.config.ts`, and no settings in a subfolder.

## GitHub

- **Push** shows the commits and who can read the repo, and pushes exactly those.
  It never forces.
- **Secrets:** all outgoing commits are checked, also for what a later one takes
  out again. The text says where and which kind, never the value.

- **Agents read private repos through the panel,** if the owner allows it for the
  project. `/etc/gitconfig` in the container leads git to the project's relay, and
  the relay adds the login that `gh` has. A token inside would do more than read,
  and an agent could keep it.
- **The relay knows only the two requests that git reads a repo with.** It asks
  GitHub without the login first, so public repos never get it. Git LFS isn't
  among the two.
- **The owner's list is asked for each request,** so what is taken back ends at
  once. An agent can change its project's remote, so the list has the repo's name
  as the owner saw it.
- **New commits are forced to the disk** in the containers (`core.fsync`). When
  the PC lost its power right after one, git's files were damaged.

## Other machines

- **The connection is the PC's own `ssh`,** with your settings and keys. Nothing
  of it enters a container. Programs run in tmux there, so they go on without the
  page.
- **A lost connection never comes back by itself.** Otherwise a wrong password
  could be tried until the machine locks you out. For the same reason, the look
  for agents' states never logs in.
- **An agent may use a machine** only if you allow it, for one project and one
  machine at a time. abgen makes a key for just that pair. With it, the agent can
  do whatever that login can.
- **Taking it back** removes the key on both sides. If the machine can't be
  reached, the panel goes on saying so.
- `ssh` takes the first value of an option, so special ones go before the usual
  ones. It is always `ssh … -- host command`: a command that starts with `-`
  would be an option, and could run a program on the PC.

## Notifications, and start at login

- **Notifications** come from the program and not from the page, so that they
  also come with the browser closed.
- **The service runs a copy** in `~/.local/bin`. If abgen is one of your projects,
  an agent in there mustn't change what runs at the next login.
- **Open projects go on** when the panel ends or is updated: systemd stops only
  the panel's own process (`KillMode=process`).
- **Some desktops don't tell systemd that they are there,** such as Xfce and i3.
  For those, a file in `~/.config/autostart` starts the service.

## Deleting

- **A project goes to the desktop's trash,** with its conversations and its entry
  in the list. What is on GitHub or online stays.
- **Keys for other machines are taken back first.** If a machine can't be
  reached, nothing is deleted, because nothing would say afterwards where the key
  still works.
- **Without its environment,** a project keeps its folder and, if the owner wants,
  its conversations. They are moved to a new home by name, never through a link:
  an agent could have made one that leads into another project's home. Keys for
  other machines stay, since only their owner takes them back.
- **A project on another disk** goes to the trash of that disk, as the desktops'
  own rules say. Whether that works is checked before anything else is done.

## Settings

- **Programs of the system** come from the system's own packages. `pkexec` asks
  for the password, and the page shows the command first.
- **GitHub's login** is `gh`'s own. Other programs on the PC use it too, so the
  page doesn't offer to end it.
- **Cloudflare** needs a token that you paste once. A login with a click would
  need an app that is registered there for good.
- **The folder of projects** can't be your home folder, one above it or a hidden
  one: every folder in it is shown as a project, and may be opened to an agent.
- **A changed setting counts at once.** Only another folder needs new parts for
  the open projects, so it can't change while one is open or being deployed.
- **Each folder of projects has its own list,** conversations and downloads,
  because two folders can have projects of the same name. `places.json` says where
  they are. When a folder is gone and the new one has a project of it, it was
  moved, and keeps them.
- **`settings.toml` belongs to the owner.** The page changes only what was changed
  on it, and nothing if there is a mistake in the file.
