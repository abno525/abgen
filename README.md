# abgen

**Build your projects with Claude Code, and see all of them in one place.** You
write down an idea. Claude builds it on the left, and you see the result on the
right.

![An open project: a conversation with Claude on the left, and the page that it made on the right](docs/workspace.png)

abgen is a panel in your browser that runs only on your own Linux PC.

- **Start something new** by describing it: a website, a program, or a paper.
- **Let Claude work safely.** Each project has a container of its own, so an
  agent's mistake can't touch your other files.
- **Watch the result** beside the conversation. For papers, that is the PDF.
- **Know who needs you.** You see which agents work, which are done, and which
  have a question.
- **Back it up and put it online** with "Push" (GitHub) and "Deploy"
  (Cloudflare).

![The list of all projects, with the details of one of them](docs/list.png)

<sub>The projects and the conversation in these pictures are made up.</sub>

## Get started

**You need** a PC with Linux, an Intel or AMD processor, about 5 GB of free disk
space, and a Claude subscription. abgen can install everything else on openSUSE,
Fedora, Debian 13, Ubuntu 26.04, Arch and their relatives. Ubuntu 24.04 is too
old.

**1. Install abgen.** Write this in a terminal:

```
curl -fLO https://github.com/abno525/abgen/releases/latest/download/abgen-linux-x86_64
chmod +x abgen-linux-x86_64
./abgen-linux-x86_64 install
```

From now on, abgen starts when you log in. You can delete the file that you
downloaded. To only try abgen out, leave out `install`: then it ends with Ctrl+C.

**2. Open <http://abgen.localhost:7490/>.** The first page shows what is missing
on your PC, with a button to get it. GitHub, Cloudflare and DeepSeek can wait until
you want them.

**3. Make your first project.** Write what you want under "What are you making
next?", choose what it is, and press "Create":

| | |
|---|---|
| Page | A website without a server |
| Worker | A website with a server, at Cloudflare |
| Go | A program without a page |
| Writing | Papers in LaTeX, and notes |
| Blank | An empty folder, for anything else |

The first project takes several minutes to open, because abgen gets the programs
that projects need. Later ones open in seconds. Claude asks you to log in once in
each project, and then starts on your idea.

## Every day

| To do this | Do that |
|---|---|
| Work on a project | Double-click it in the list, or press Enter |
| Find the files that Claude made, such as a PDF | They are normal files on your PC, in `~/Projects/NAME` or the folder that you chose in "Settings" |
| Open another Claude, or a shell | **+** above the conversation. It can also run on another machine, over SSH |
| Show another page or PDF beside the first | **+** above the preview |
| Give one side more room | Drag the line between them. A double-click makes two halves again |
| Back up a project | "Push". It shows first what goes to GitHub |
| Put a site online | "Deploy" |
| Take a break | Just close the browser: everything goes on. "Stop" ends a project's programs and keeps its files and conversations |

The dot beside a project says what its agents do. With several agents, it shows
the topmost of these:

| Dot | |
|---|---|
| Full, with a **?** | An agent has a question, or needs a permission |
| Full | An agent is done: it's your turn |
| Turning ring | An agent is working |
| Grey ring | The project is open |

For the first two, you also get a notification on the desktop.

## What agents can reach

- **They can't see** your other projects, your browser or the rest of your files.
  The only login in the container is the one that the agent itself works with.
- **They can change** everything in the project's own folder.
- **They can reach** the internet and your home network. So the container protects
  you from mistakes, but not from hostile code.
- **They can't** push, deploy or log in to your other machines. Only you can push
  and deploy, in the panel. A machine you can allow, for one project at a time.

**Private GitHub repos:** agents can read only public ones. To allow more, choose
"Edit" in the project's details: the project's own repo, or every repo that you
can read. It counts at once, and `git clone`, `fetch` and `pull` then work as
usual. Your login stays outside the container. Allow every repo only where you
need it: an agent could pass on what it reads.

## If something doesn't work

| | |
|---|---|
| The panel doesn't open | `systemctl --user start abgen`. To see what is wrong: `journalctl --user -u abgen` |
| The preview is empty | "Output" shows what its server says. You can also ask Claude to show you the project there |
| An open project has no internet, after the PC changed its network | "Stop" it, and open it again |
| The PC was restarted | Open the project again. Its conversation goes on |

## More

### Update or remove abgen

To update it, do the first step of "Get started" again. Open projects go on.
[Releases](https://github.com/abno525/abgen/releases) says what is new.

`~/.local/bin/abgen uninstall` removes abgen. Your projects and settings stay. To
only end it for now, use `systemctl --user stop abgen`.

### The preview

It shows what answers on the project's port, `$PORT` in its container. abgen starts
that itself for sites, papers and notes. For anything else, such as a Go program
with a page, ask Claude to show it.

- A click on one of the project's addresses in the conversation opens it there.
  Other addresses open in a tab of your browser.
- If the project runs more than one server, write the other one's address above the
  preview, such as `localhost:3000`.

### DeepSeek

With a DeepSeek key, each project has a second Claude Code that works with
DeepSeek's models. You pay DeepSeek for it. It asks before it does something,
because Claude Code's auto mode works only with Claude's own models.

### Memory

If your own Claude Code remembers with
[Hindsight](https://github.com/vectorize-io/hindsight), so do the agents in the
containers. All agents of a project share one memory: the one that your Claude Code
has of that project when you start it in its folder. They can't reach those of
other projects.

What an agent writes there comes back later, also to your own Claude Code outside.
To leave a project out, switch it off in `~/.hindsight/coding-agent.json`:
`"banks": {"coding-agent::NAME": {"disabled": true}}`. It counts when the project is
opened the next time.

### Delete a project

"Delete" asks first, and then moves the project's folder, its conversations and its
entry in the list to your desktop's trash. To undo it, restore all three from there.
What is on GitHub or online stays, and so does its memory in Hindsight.

To make room, you can also remove only a project's environment: its container, what
the agents installed there, Claude's login and the downloads. The project's folder
stays, and its conversations too if you want. "Environments" in the settings lists
all of them with their sizes.

### Where things are

| | |
|---|---|
| `~/Projects/` | Your projects, unless you chose another folder |
| `~/.config/abgen/` | `settings.toml`, and your keys for DeepSeek and Cloudflare |
| `~/.config/abgen/claude-token` | Only if you put it there: a token that you made with `claude setup-token`. Then no project asks for Claude's login |
| `~/.local/share/abgen/` | What the containers use and keep, such as conversations, Claude's logins and downloads. For a second folder with projects, it's in `folders/2` there |
| `~/.local/share/abgen/catalog/` | One small file for each project: what it's for, state, address, port |

"Settings" writes the first two of these into `settings.toml`. abgen reads the
others when it starts:

| | |
|---|---|
| `projects` | The folder with your projects. Each one has a list of its own, and keeps it when you rename the folder |
| `domain` | New sites get an address below it, such as `name.example.org`. Without it, they get a free one at `workers.dev` |
| `catalog` | The folder with the list, if you want it somewhere else |
| `links` | Only if the page at your domain shows links from a KV namespace at Cloudflare: its ID. The key `links` in it has a list like `[{"title": "…", "url": "…"}]`, and abgen can add projects to it |

## Work on abgen

[docs/design.md](docs/design.md) says how it works, and why. You need Git and
[Go 1.27](https://go.dev/dl/), and one of the tests needs node.

```
go run ./cmd/abgen install                           # installs it as it is in this folder
go test ./...                                        # a minute at most
ABGEN_PODMAN=1 go test -run TestPodman ./internal/box  # with real containers
python3 internal/web/blocks.py                       # makes the terminal's font for lines
```

This makes the file that people download, `bin/abgen-linux-x86_64`:

```
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags='-s -w' -o bin/abgen-linux-x86_64 ./cmd/abgen
```

## License

abgen is free software under the [GNU General Public License](LICENSE), version 3
or any later version. What it copies into a new project, from `templates/`, is
yours without any condition. The works of others in it have their own licenses:
see "What abgen is made of" in "Settings".

abgen isn't made or approved by Anthropic, Cloudflare, DeepSeek or GitHub. It
runs their unmodified programs, with your own accounts.
