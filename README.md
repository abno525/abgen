# abgen

One place to start, build and see your projects: a panel at
<http://abgen.localhost:7490/>, only on this PC. Each open project has a
container of its own, with Claude Code, on your subscription or with DeepSeek, a
shell and a preview.
For papers and notes, the preview is the PDF, typeset again while you write.

The containers protect your other files from an agent's mistakes, not from hostile
code: they reach the internet and your home network.

## Start it

abgen is one file, for Linux on a PC with an Intel or AMD processor:

```
chmod +x abgen-linux-x86_64
./abgen-linux-x86_64
```

It opens the panel in your browser. The first page shows what is missing on this
PC, and gets it for you. abgen ends with Ctrl+C. To have it always there, tick
"Start abgen when I log in" in "Settings": that puts a copy into `~/.local/bin`.

**The first project takes a while to open.** abgen makes a container image then,
with Node, Go, Rust, Python and LaTeX in it. That takes several minutes, and about
5 GB of your disk. The first time you put something online needs another 0.5 GB.
Later, a project opens in a few seconds.

**To update abgen,** download the new file and install it. Open projects go on:

```
chmod +x abgen-linux-x86_64
./abgen-linux-x86_64 install
```

From this folder, `go run ./cmd/abgen install` does the same with your own
changes.

| | |
|---|---|
| See what it says | `journalctl --user -u abgen` |
| Stop or start it | `systemctl --user stop abgen`, `systemctl --user start abgen` |
| Start it at login, or not | "Settings", at the bottom |
| Remove it from this PC's services | `~/.local/bin/abgen uninstall` |
| Open the panel | `~/.local/bin/abgen` |
| Print the list of projects | `~/.local/bin/abgen list` |

## Settings

"Settings" at the top right shows what abgen needs on this PC, and gets it for
you: it installs programs, and connects GitHub, Cloudflare and DeepSeek. It opens
by itself the first time, and while something is missing that no project can do
without.

| | | |
|---|---|---|
| Needed | Git, Podman, Claude Code | Claude Code works on your Claude subscription. It asks you to log in once in each project |
| When you want them | GitHub | backs up projects in private repos |
| | Cloudflare | puts projects online |
| | DeepSeek | a second Claude Code, which works with DeepSeek's models on your key there. It asks before it does something: Claude Code's auto mode works only with Claude's own models |

You can change or remove a key there. Removing only deletes it from this PC: the
same question has a link to where you can end the key itself.

The rest is in `~/.config/abgen/settings.toml`. "Settings" writes the first two,
and abgen reads the others when it starts:

| | |
|---|---|
| `projects` | The folder with your projects. Without it: `~/Projects`. Each folder has a list of its own, and keeps it when you rename the folder |
| `domain` | New sites get an address below it, such as `name.example.org`. Without it, they get a free one at `workers.dev` |
| `catalog` | The folder with the list, if you want it somewhere else than in `~/.local/share/abgen` |
| `links` | Only if the page at your domain shows links from a KV namespace at Cloudflare: its ID. The key `links` in it has a list like `[{"title": "…", "url": "…"}]`, and abgen can add projects to it |

## The preview

It shows what answers on the project's port in its container. abgen starts that
itself for sites, papers and notes. For anything else, such as a Go program with
a page, ask Claude to show it: it has the command `preview` for that, which also
starts it again the next time you open the project.

- Back, Forward and an address field are above it.
- A click or Ctrl+click on one of the project's addresses in a terminal opens it
  there. Other addresses open in a tab of your browser.
- **+** above it opens another page beside the first, in a tab: a second PDF, or
  another page of the site. Ctrl+click on a link in the preview does that, too.
- If the project runs more than one server, write the other one's address there,
  such as `localhost:3000`, or click it in a terminal.
- Drag the line between the two sides to give one more room, or all of it. A
  double-click makes two halves again.
- The project's own port is in `$PORT` in its container. Only that one has an
  address that works outside the panel, too.

## Memory

If your own Claude Code remembers with
[Hindsight](https://github.com/vectorize-io/hindsight), so do the agents in the
containers. All agents of a project share one memory: the one that your Claude
Code has of that project when you start it in its folder. They can't reach those
of other projects. Without Hindsight on this PC, there is none.

What an agent writes there comes back later, also to your own Claude Code
outside. To leave a project out, switch it off in `~/.hindsight/coding-agent.json`:
`"banks": {"coding-agent::NAME": {"disabled": true}}`. It counts when the project
is opened the next time.

## What the dots mean

| | |
|---|---|
| **?** in a full dot | An agent has a question, or needs a permission |
| Full dot | An agent is done: it's your turn |
| Turning ring | An agent is working |
| Grey ring | The project is open |

With several agents in a project, the list shows the topmost of these. You also
get a notification on the desktop for the first two. "Notifications" at the
bottom of the list switches that off.

## Delete a project

"Delete" is beside "Edit". It asks first, and then moves the project's folder,
its conversations and its entry in the list to your desktop's trash. To undo it,
restore all three from there. What was downloaded for it is deleted. What is on
GitHub or online stays, and so does its memory in Hindsight.

To make room, or to start afresh, you can also remove only a project's
environment: its container, what the agents installed there, Claude's login and
the downloads. The project's folder stays, and its conversations too if you want.
"Environments" in the settings lists all of them with their sizes.

## Where things are

| | |
|---|---|
| `~/.config/abgen/` | `settings.toml`, and your keys: `deepseek-key`, `cloudflare-token` |
| `~/.config/abgen/claude-token` | Only if you put it there: a token that you made with `claude setup-token`. Then no project asks for Claude's login |
| `~/.local/share/abgen/` | What the containers use and keep, such as conversations, Claude's logins and downloads. For a second folder with projects, it's in `folders/2` there |
| `~/.local/share/abgen/catalog/` | One small file for each project: what it's for, state, address, port |

## Work on it

[docs/design.md](docs/design.md) says how it works, and why. You need Go 1.27, and
node for one of the tests.

```
go test ./...                                        # a minute at most
ABGEN_PODMAN=1 go test -run TestPodman ./internal/box  # with real containers
python3 internal/web/blocks.py                       # makes the terminal's font for lines
```

This makes the file to give to others, `bin/abgen-linux-x86_64`:

```
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags='-s -w' -o bin/abgen-linux-x86_64 ./cmd/abgen
```

It needs Linux with systemd. "Settings" can install the rest on openSUSE, Fedora,
Debian 13, Ubuntu 26.04, Arch, and their relatives. Ubuntu 24.04 is too old.

## License

abgen is free software under the [GNU General Public License](LICENSE), version 3
or any later version. What it copies into a new project, from `templates/`, is
yours without any condition. The works of others in it have their own licenses:
see "What abgen is made of" in "Settings".

abgen isn't made or approved by Anthropic, Cloudflare, DeepSeek or GitHub. It
runs their unmodified programs, with your own accounts.
