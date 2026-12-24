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
  memory for agents, a Git server, a board for tasks.

## Isolation

It protects against an agent's mistakes, not against hostile code.

- **A container sees** the project's folder at its normal path, a home folder of
  its own, and shared caches for downloads. It doesn't see other projects,
  `~/.ssh`, `~/.config`, the browser's data or Podman's socket.
- **Limits to know about:** it reaches the internet and the home network, and an
  agent can read the key that it runs with.
- **The PC's own services stay out of reach** only with pasta's options
  `--map-guest-addr none` and `--outbound-if4`. Without the second one, whatever
  listens on all addresses could be reached through the addresses that the PC has
  for other containers. The PC's hosts file isn't copied in either.
- **Settings are filtered.** Your theme, model, skills and plugins come along.
  `env`, hooks, permissions and MCP servers don't: they can hold keys, or start
  programs.
- **Claude still asks for permission.** Only its own sandbox for commands is off,
  because the container does that job.
- **The list of projects is read-only inside,** and isn't kept in the projects:
  some repos are public, and an agent could change a file that is kept there.
- **One image for all** (Debian 13) has Node, Go, Rust, Python, LaTeX and tmux.
  That makes it large, about 4.5 GB, and simple.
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
- **A link never opens a project.** Only a click or a key in the panel does.
- **A control shows only when it works.**
- **Before the PC runs git in a project,** `internal/gitsafe` looks for hooks and
  settings that would start a program. Only harmless settings pass. Otherwise the
  list says "Git not checked".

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
- **omp** gets a list of models with only DeepSeek in it.
- **Keys** come in on standard input when an agent starts, so that
  `podman inspect` and the list of processes don't show them. They go to
  `/opt/abgen/claude` and `/opt/abgen/omp` only, not to a program of that name in
  the project.
- **What an agent is doing** comes from Claude's hooks and an extension for omp.
  They write one word into a file: "asking", "waiting" (it's your turn) or
  "working". Claude has no signal for "the permission was given". After a long
  command was allowed, its tab shows a question until the command ends.
- **A tab is a folder,** `~/.abgen/tabs/claude-2`, in the project's home. A hook
  keeps each Claude's conversation there, so that each goes on with its own.
- **Claude's first screens** are skipped with `hasCompletedOnboarding`, which
  isn't documented. If that stops working, they come back once per project.
- **Lines and blocks in the terminal** come from a small font of our own.
  xterm.js can draw them itself only with WebGL, which some browsers switch off.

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
- **The upload** runs in a container of its own, with abgen's version of
  wrangler: the project's could be anything, and would get the token. The
  project's folder is an overlay there that is thrown away. The settings are
  compared once more with the ones that were shown, before the token is read.
- **Files that must not be public stop it,** such as `.git`, `.env*` and private
  keys in the folder of static files. wrangler would publish them.
- **A new address** is looked up at the zone's own servers. If the PC were asked
  too early, it would remember for half an hour that it isn't there.
- **Limits:** no way back to an older version, no Pages projects, no
  `cloudflare.config.ts`, and no settings in a subfolder.

## GitHub

- **Push** shows the commits and who can read the repo, and pushes exactly those.
  It never forces.
- **Secrets:** all outgoing commits are checked, also for what a later one takes
  out again. The text says where and which kind, never the value.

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

## Deleting

- **A project goes to the desktop's trash,** with its conversations and its entry
  in the list. What is on GitHub or online stays.
- **Keys for other machines are taken back first.** If a machine can't be
  reached, nothing is deleted, because nothing would say afterwards where the key
  still works.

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
