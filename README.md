# sparebox

**Your coding agents live on a small server. Your fast computer sits idle. sparebox lets the first borrow the second, safely.**

[Français](README.fr.md)

[![CI](https://github.com/PierreEbele/sparebox/actions/workflows/ci.yml/badge.svg)](https://github.com/PierreEbele/sparebox/actions/workflows/ci.yml)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/how-it-works.en.dark.svg">
  <img src="docs/how-it-works.en.light.svg" alt="Agents put jobs in a queue on the server. Your PC and your home server call the server over SSH, take jobs, run them in throwaway boxes without network, and return the results. The two machines never talk to each other.">
</picture>

## Why

Running AI agents on a server is comfortable: they keep working when your laptop is closed, and you can reach them from your phone. But a cheap server is slow. As soon as an agent converts a video, builds a large project or runs a long test suite, everything else on it crawls.

You probably own a much faster machine that does nothing most of the day. The usual ways to use it are not great:

- **Give the agent SSH access to your PC**: it can now read your files, your browser, your keys.
- **Run the agents on your PC**: they stop when it sleeps, and your accounts have to live there too.
- **Rent a bigger server**: you pay all month for a few heavy minutes.

With sparebox, an agent types one command. Its folder goes to a sealed box on your PC, the work runs there, the results come back, and the box is destroyed.

```console
$ sparebox run -d . -r out -- ffmpeg -i talk.mov out/talk.mp4
[sparebox] sent 812.4 MB
[sparebox] left out: .env, .git
[sparebox] job runs on pc
...
[sparebox] received out/talk.mp4
```

If your PC is off, another machine takes the job. If they are all off, the command says so at once (code 75), and the agent does the work on the server as before.

## An example: T3 Code

Say you run [T3 Code](https://github.com/pingdotgg/t3code) on a small cloud server, to follow several coding agents from any browser. You ask one of them: *"make vertical clips from these 20 videos"*.

| | Without sparebox | With sparebox |
|---|---|---|
| Where it runs | On the 2 cores of the server | On your PC and your home server, together |
| Your other agents | Slowed down until it is over | Not affected |
| Your accounts | On the server | Still only on the server |
| What your PC exposes | | No open port, no file, no key |

The agent cuts the work by itself:

```bash
sparebox run -d . -r clips --each 'videos/*.mp4' -- './clip.sh "$SPAREBOX_ITEM"'
```

Each video is one part. Your PC takes as many as it has room for, your home server takes the others, and all the clips land in `clips/` on the server. Nothing changes in T3 Code itself: sparebox is a command, so it works with any agent that can use a terminal.

## Install

You need Linux on every machine (amd64 or arm64), an SSH server on the hub, and [Podman](https://podman.io) or Docker on the machines that lend their power. Nothing else: no open port, no domain, no VPN, no service on the hub.

With Podman, the package `crun` is recommended. If only `runc` is there, often because it came with Docker, sparebox works with it too. `worker setup` starts a box before it says that the machine is ready, and tells what is wrong if it cannot.

sparebox is a single file. On the server and on each machine:

```bash
arch=$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
curl -fLo sparebox "https://github.com/PierreEbele/sparebox/releases/latest/download/sparebox-linux-$arch"
install -Dm755 sparebox ~/.local/bin/sparebox
sparebox version
```

If the command is not found, `~/.local/bin` is not in your `PATH` yet: log in again, or add it. Each [release](https://github.com/PierreEbele/sparebox/releases) comes with a `SHA256SUMS` file. To check that a program was built by this repository: `gh attestation verify sparebox --repo PierreEbele/sparebox`.

To build it yourself, with Go 1.25 or later:

```bash
git clone https://github.com/PierreEbele/sparebox && cd sparebox
make install     # into ~/.local/bin
```

**1. On the machine that lends its power:**

```bash
sparebox worker setup --hub you@your-server --name pc
```

It creates a key for this machine only, shows the fingerprint of the server for you to compare, and prints a command.

**2. On the server,** run that command:

```bash
sparebox machine add pc "ssh-ed25519 AAAA..."
```

**3. Back on the machine,** check that the walls hold, then start:

```bash
sparebox worker check
sparebox worker on
```

On a machine where nobody stays logged in, also run `loginctl enable-linger`.

Repeat for each machine, then choose who goes first: `sparebox machine order pc homeserver`.

**4. Tell your agents.** `sparebox skill` prints short instructions, ready to be saved as a skill or added to the file your agent reads. For agents that prefer tools, add `sparebox mcp` as an MCP server (command `sparebox`, argument `mcp`). Its tools answer within a minute, because many clients give up after that: a longer job goes on, and the agent follows it with `wait`.

## Use

```bash
sparebox run -d . -r dist -- npm run build            # wait for the result
sparebox run --on pc -d . -- npm test                 # on this machine only
sparebox run -c 4 -m 8g -t 240 -r out -- ./long.sh    # 4 cores, 8 GB, 4 hours
sparebox run --gpu -r out -- python3 train.py         # NVIDIA card, if the machine lends it
sparebox run --detach -r out -- ./long.sh             # prints an id, to use with logs, wait or cancel
sparebox run -x '*.mp4' -x cache -r out -- ./job.sh   # leave these files out of what is sent
sparebox run --urgent -r out -- ./short.sh            # first in the queue
sparebox run --queue -r out -- ./long.sh              # wait even if every machine is off
sparebox run --split 4 -- './test.sh $SPAREBOX_PART $SPAREBOX_PARTS'
sparebox status
```

`sparebox run -h` lists every option.

### Tools

Boxes start almost empty: Debian and bash. Put the list of what a project needs in `sparebox.tools`, at its root:

```
apt: ffmpeg jq
pip: numpy pillow==11.0
npm: typescript
```

The first run installs them, and the image is kept for the next ones. It is deleted after two weeks without use. You can also lend an image of your own: `sparebox worker set image.video=localhost/my-video-tools`, then `sparebox run --image video`.

### Defaults

If your agents always need the same options, choose them once, on the server:

```bash
sparebox defaults image=video cpus=4 memory=6g retry=on     # also: minutes=60, third-party=on
sparebox defaults                                           # show them
sparebox defaults image=                                    # remove one
```

- They apply to `sparebox run` and to the MCP server. An option on the line wins: `-c 1`, `--retry=false`, `--image none`.
- The image is left aside when the project has a `sparebox.tools`, or with `--tools`: the project brings its own tools.
- `sparebox skill` and the MCP server tell the agents what you chose.
- They are in a private file, `~/.sparebox/hub/defaults.json`. A project cannot change them, but an agent under the same account can.

### Several machines at once

`--split N` makes N parts, and `--each PATTERN` one part per file. They are spread over the machines that have room. Parts cannot talk to each other: that would mean opening a network between your machines. When a step needs every result, run it afterwards, since the results are all back on the server.

### Wake a sleeping machine

Give a machine a wake command, on the server, and it is woken when a job waits and nobody else can take it soon: at once if no other machine is there, after 30 seconds if they are all full.

```bash
sparebox machine wake pc -- wakeonlan 00:11:22:33:44:55          # Wake-on-LAN
sparebox machine wake pc -- ssh homeserver wakeonlan 00:11:22:33:44:55    # from another machine of the same network
sparebox machine wake vm --wait 5m -- instabox wake my-vm        # a cloud machine that pauses when idle
sparebox machine wake vm off                                     # never wake it again
```

- `sparebox run` says that it is waking a machine, waits 3 minutes at most (`--wait` changes it), then ends with code 75.
- There is one try at a time for each machine. After a failure, the next one comes 5 minutes later, then 10, 20, up to 3 hours.
- A machine you turned off or put on pause with `sparebox worker` is never woken. One that stopped with the computer can be.
- The command knows nothing about the job. Neither the command nor what it prints is ever shown, since it may hold a key.
- The machine must have connected once, and sparebox must start with it: run `loginctl enable-linger` there.
- sparebox keeps the command as you wrote it, so **never write a key in it**: use a script, as below.
- sparebox never keeps a machine awake without work. Follow the rules of whoever rents it to you.

When the wake command needs a key, put the key in a private file and let a small script read it. sparebox then knows only the path of the script, and the key is in no setting, no list of processes and no log:

```bash
mkdir -p ~/.config/wake && chmod 700 ~/.config/wake
(umask 077; read -rsp "Key: " k; printf '%s' "$k" > ~/.config/wake/vm.key)     # typed, so not kept in the history
cat > ~/.config/wake/vm.sh <<'EOF'
#!/bin/sh
INSTABOX_API_KEY=$(cat "$HOME/.config/wake/vm.key") || exit 1
export INSTABOX_API_KEY
exec instabox wake my-vm
EOF
chmod 700 ~/.config/wake/vm.sh
sparebox machine wake vm --wait 5m -- "$HOME/.config/wake/vm.sh"
```

Agents that run under the same account can read that file. Give the key as few rights as you can: one that wakes a machine may also run commands in it.

The commands above are examples: install and test yours first. Wake-on-LAN has to be turned on in the settings of the computer, and does not cross the Internet, hence the second line.

### Machines of a third party

A rented machine is a real help, but your files are copied to someone else's computer. Mark it, and it gets nothing by default:

```bash
sparebox machine add --third-party vm "ssh-ed25519 AAAA..."    # or, later: sparebox machine third-party vm on
```

Only the jobs you allow go there: with `sparebox run --third-party`, or for a whole project with an empty file named `sparebox.third-party` at its root. Look at that file before you run a project made by someone else. `sparebox defaults third-party=on` allows them for every project.

When you allow them for every project, one machine can still be more limited than the others:

```bash
sparebox machine add --third-party=ask vm "ssh-ed25519 AAAA..."    # or, later: sparebox machine third-party vm ask
```

That one ignores the defaults: it only gets the projects that have the file, and the jobs sent with `--third-party`.

To keep a project on your own machines whatever the other settings say, put an empty file named `sparebox.private` at its root, or use `sparebox run --private`. The most private answer always wins:

- the file also covers the folders inside, when only one of them is sent;
- a bigger folder with a private project somewhere inside stays at home too, unless that project is left out by `.gitignore` or `.spareboxignore`.

### Notes between agents

`sparebox note "..."` leaves a tip, and `sparebox notes` reads them. An agent that found the right option saves an hour for the next one. With `--on NAME`, a tip is about one machine only, and shows `@NAME`; `sparebox notes --on NAME` shows those and the general ones.

### Stats

`sparebox stats` tells what each machine did for you. `--days 7` keeps the last days, `--on NAME` one machine.

```
Since 2026-01-05

desktop
  runs       50: 47 succeeded (94%), 2 failed, 1 cancelled
  work       120h05m, the longest 6h12m (20260109-081502-1f0c9a7e)
  queue      14s of wait on average
  processor  71% of the cores given to the runs, on average
  memory     5.2 GB at the highest
  data       38.4 GB sent, 6.1 GB received
  wake-ups   4
```

- A job started again on another machine counts as one run on each. One that never started does not count.
- Work goes from the moment the machine takes the job until it is over, transfers and installation of tools included. Two runs at the same time count twice.
- Processor is what the box used, out of the cores the job had asked for, over that whole time. 100% means that a job had no core to spare.
- Memory includes the files that Linux keeps at hand, so a job that reads large files often gets close to its limit.
- Data is the folders sent and the results received. It leaves out the output of the commands.
- A wake-up counts when a job started after it.
- What nobody measured is said to be so, and is never counted as zero. Processor and memory are read by the machine, outside the box, so they need a recent version there, and Linux 5.19 for memory.

#### Labels

To know what the work was for, give each job a label, in one word:

```bash
sparebox run --label build -r dist -- npm run build
echo build > sparebox.label                            # or once for the whole folder
```

- A label is 1 to 24 characters among `a-z`, `0-9` and `-`. The words are yours to choose.
- The file is read at the root of the folder that is sent, not in the ones above. The option wins over it.
- A wrong label in the option is an error, and nothing is sent. A wrong file is only a warning: the job goes without a label.
- With `--split` and `--each`, every part has the label. So does a job started again elsewhere.
- It is not part of what a machine is asked to do. The file `sparebox.label`, however, is copied with the rest of the folder.

`sparebox stats` then ends with one line for each label. The runs from before are counted without a label.

The figures come from `~/.sparebox/hub/runs.jsonl`: one line for each run, without the command, the folder or any file name. It does hold the label of the job, if you give one: write nothing private there.

`sparebox stats --json` is meant for programs. Every field is always there, `null` when nothing was measured. A later version may add fields. If one had to change, `version` would too.

| Field | |
|---|---|
| `version` | 1 |
| `days`, `from`, `to` | What was asked with `--days`, or `null`. Start of the period, or of the first run. Now |
| `machines` | One object for each machine, with its `name` and the fields below. Removed machines stay |
| `total` | The same fields for all of them, without `name` |
| `labels` | One object for each label that has a run: its `name`, or `null` for the runs without a label, the fields below, and its own `machines`. The most work first, and `null` last. Empty when there is no run |
| `runs`, `succeeded`, `failed`, `cancelled` | Numbers of runs. The last three add up to the first |
| `gpu_runs` | Runs that asked for the graphics card |
| `seconds` | Work |
| `wait_seconds_average` | Wait in the queue |
| `cpu_seconds`, `cpu_percent` | Processor time, and share of the cores given to the runs, from 0 to 100 |
| `memory_peak_mb` | Highest memory of a single run |
| `sent_bytes`, `received_bytes` | Data |
| `wakes` | Wake-ups |
| `longest` | `job`, `machine`, `started` and `seconds` of the longest run, or `null` |
| `measured` | `wait`, `cpu`, `memory`, `data`, `wakes`: on how many runs each figure stands |

```json
"labels": [
  { "name": "montage", "runs": 12, "...": "...", "machines": [ { "name": "desktop", "runs": 12, "...": "..." } ] },
  { "name": null, "runs": 3, "...": "...", "machines": [ { "name": "desktop", "runs": 3, "...": "..." } ] }
]
```

## Security

Agents run code nobody has read. sparebox assumes that this code can be hostile.

**What is protected**

- **Your files.** A job sees the folder that was sent, and nothing of the machine.
- **Your network.** A box has no network at all: no Internet, no local network, no way to call home.
- **Your machine.** No administrator rights, no way to gain some, a read-only system, a filter on system calls, and hard limits on processor, memory and number of processes. A job that fills the disk is stopped.
- **Your secrets.** `.env` files, private keys, credentials and `.git` are never sent, and the command shows what it left out. Add your own patterns to `.spareboxignore`.
- **Your server.** Machines call it, never the opposite. Each one has its own key, which can only take jobs and return results: no terminal, no port forwarding. What comes back can only be written where you asked.
- **The other machines.** They do not know each other, and one cannot see the jobs of another.

Installing tools does need the Internet. It happens in a separate box that never sees your project, through a filter that only allows public addresses.

**What is not protected**

- A flaw in the Linux kernel, Podman or Docker could let a job out. Keep them up to date. For code you believe to be hostile, use a virtual machine.
- Someone who controls a machine can read the jobs sent to it and return false results. Only add machines you trust, and check what comes back before running it.
- A secret in a file with an ordinary name is sent like any other file.
- Docker usually works as administrator, so an escape would be worse than with Podman, which sparebox prefers for that reason.
- With `--gpu`, the job can talk to the NVIDIA driver. The card is off by default, and has to be allowed on the machine, then asked for by the job.
- Disk use is checked every 2 seconds, so a job can go a little over its limit.

## Pause, turn off, remove

On the machine:

| Command | Effect |
|---|---|
| `sparebox worker pause` | Finishes the current jobs, takes no more. `resume` to go on |
| `sparebox worker off` | Stops everything now, and stays off after a reboot. `on` to start again |
| `sparebox worker remove` | Deletes the service, boxes, images, settings and key, and revokes the key on the server |

On the server, `sparebox machine remove NAME` revokes a machine at once, even a lost or stolen one.

### Icon and window

`sparebox tray on` puts an icon on desktops that support them, such as KDE, now and at each login. `sparebox tray off` takes it away, and so does `worker remove`. Nothing is added to a machine unless you ask.

The icon is a small computer screen: grey when your computer is free, orange when an agent is using it and filled with the processor used, crossed out when sparebox is off. A message tells you when an agent starts, and when you can turn the computer off again.

Click the icon to open a small window, click again to close it. `sparebox window` opens it too. It says whether you can turn the computer off, what is running, and how much processor and memory it used in the last five minutes. From there you can pause, turn off, stop one job, look at the last ones, and change what is lent. It speaks English or French, like your system.

The window needs Python 3 and PySide6 (`python3-pyside6.qtwidgets` on Debian). It stays ready beside the icon, hidden, so that it comes at once: about 75 MB for both, and next to no processor. Some Wayland desktops choose where the window goes.

Without PySide6, or with `sparebox window --browser`, it is a local page in your browser. That page is served only while it is open, on `127.0.0.1` and a random port, with a link that works once, and it refuses requests from other sites. It loads nothing from the Internet. On a computer shared with people you do not trust, know that another account could see that link in the list of processes while the page opens.

## Settings

`sparebox worker set cpus=2 memory=4g` changes what a machine lends. It applies within a few seconds, to the next jobs. Those already running keep what they were given.

| Setting | Default | |
|---|---|---|
| `cpus`, `memory` | half, a third | Most that all jobs can use together |
| `disk` | 40g* | Most that one job can write |
| `min-free` | 20g* | Jobs stop when the disk has less left |
| `max-minutes` | 720 | Longest job |
| `busy` | 70 | Takes no new job while you use more than this share of the processor |
| `gpu` | off | Lend the NVIDIA card |
| `tools` | on | Allow projects to install tools |
| `cache` | 20g* | Space for images with tools |
| `image.NAME` | | Lend an image you made |

\* Less on a small disk: 40 %, 15 % and 20 % of its size. A 20 GB disk gets 8g, 3g and 4g. When there is no room for a job, `worker check` and `worker status` say so.

Jobs always run at low priority: your own programs go first.

## How it works

The queue is a folder on the server, `~/.sparebox`. Each machine keeps one SSH connection open and waits. Its key is tied to a single command, `sparebox gate`, which hands out jobs in order: urgent ones first, then the oldest. The first machine in your order of preference that has enough free cores and memory gets the job. A large job that has waited 10 minutes stops being overtaken by small ones.

When a connection drops, the job goes on and the output catches up later. When a machine disappears for 90 seconds, the agent is told, or the job starts again elsewhere if it was sent with `--retry`. When a machine has just stopped, `sparebox run` waits for it for 30 seconds before it gives up, since it may be restarting.

## Limits

Linux only. NVIDIA cards only. No network inside a job. Work that cannot be cut into independent parts runs on one machine.

## Tests

```bash
make test    # quick
make e2e     # real SSH server, real boxes, attempts to escape
```

## License

[MIT](LICENSE)
