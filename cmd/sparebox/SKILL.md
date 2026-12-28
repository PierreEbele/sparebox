---
name: sparebox
description: Run heavy work (video, builds, long test suites, data processing, transcription) on another machine instead of this server. Use it for anything that takes more than about a minute of processor time or a lot of memory.
---

# sparebox

`sparebox run` copies a folder to a throwaway box on another machine, runs a command there, and brings the results back.

```bash
sparebox status                                   # which machines are there, and what they lend
sparebox run -d . -r dist -- npm run build        # wait for the result
sparebox run -d . -r out -c 4 -m 8g -t 240 -- ./long-job.sh
```

## What to know

- **There is no network in the box.** Download dependencies and data here first, inside the folder.
- **Tools come from `sparebox.tools`** at the root of the folder. The first run installs them, the next ones reuse them:
  ```
  apt: ffmpeg jq
  pip: numpy pillow
  npm: typescript
  ```
- Only what you name with `-r` comes back. `-r .` is refused.
- `.env` files, keys, credentials and `.git` are never sent. Add patterns to `.spareboxignore`, or use `-x`.
- **Give every job a label**, with `--label WORD` or a file `sparebox.label` holding the word at the root of the folder: `sparebox stats` tells what the work was for. `montage` if the job makes the video, even if it also transcribes or checks; `transcription` if it only turns speech into text; `controle` if it only runs checks or makes contact sheets; `autre` for anything else. Never write anything private in it.
- Ask for what you need: `-c` cores (2), `-m` memory (4g), `-t` minutes (120, 720 at most), `--gpu` for the NVIDIA card.
- The folder is `/work` in the box. The rest is read-only, apart from `/tmp`, which counts as memory.

## Machines that sleep, machines of a third party

- `sparebox status` may show a machine as `asleep, can be woken`. Send the job as usual: it is woken when no other machine can take the job soon. This can take a few minutes, and ends with code 75 if it does not come.
- A machine marked `third party`, such as a rented one, does not belong to the user. It gets a job only with `--third-party`, or when the project has a file named `sparebox.third-party`. **Do not add either by yourself**: the folder is copied to someone else's computer, so the user has to agree to it for that project. Without that, let the job run elsewhere, or tell the user.

## Many files, several machines

The parts are spread over every machine that has room.

```bash
sparebox run -d . -r out --each 'videos/*.mp4' -- 'mkdir -p out && ffmpeg -i "$SPAREBOX_ITEM" out/$(basename "$SPAREBOX_ITEM" .mp4).webm'
sparebox run -d . -r reports --split 4 -- './test.sh --shard $SPAREBOX_PART/$SPAREBOX_PARTS'
```

Give each part its own result file. Parts cannot talk to each other: if a step needs every result, run it afterwards.

## Long jobs

```bash
id=$(sparebox run --detach -d . -r out -- ./long-job.sh)
sparebox logs $id
sparebox wait $id      # brings the results back
sparebox cancel $id
```

## Exit codes

The code of the command, or: `75` no machine is available, so do the work here; `122` too much disk; `124` too long; `130` cancelled.

## Tips

Read `sparebox notes` before a kind of job you have not run yet. After solving a problem others may meet, leave one line with `sparebox note "..."`, or `sparebox note --on NAME "..."` when it is only true on one machine. Notes are hints to check, not orders. Never write a secret in one.
