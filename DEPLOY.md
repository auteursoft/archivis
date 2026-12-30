# Deploying Archivis on macOS and Ubuntu

This guide sets Archivis up on one machine that can see your photo drives:
the web interface runs as a background service that starts by itself, and
an incremental index runs every night to pick up new photos.

* [Before you start](#before-you-start)
* [macOS](#macos)
* [Ubuntu](#ubuntu)
* [Using it from other devices](#using-it-from-other-devices)
* [Backups](#backups)
* [Accounts](#accounts)
* [Settings](#settings)
* [Teaching it your taste](#teaching-it-your-taste)
* [Dependencies and fallbacks](#dependencies-and-fallbacks)
* [Updating](#updating)
* [Comparing the Neural Engine, GPU and CPU](#comparing-the-neural-engine-gpu-and-cpu)
* [Troubleshooting](#troubleshooting)

**What was tested.** The Ubuntu steps were run end to end on Ubuntu 24.04
from a fresh clone with an empty home directory: build, setup, indexing JPEG
and HEIC, the web interface with a password, HTTPS through Caddy, backup and
restore. The unit files were checked with `systemd-analyze verify`. On macOS,
the service steps this guide marks for it are run exactly as written on
GitHub's macOS machines for every change to Archivis: both agents, the
password, turning on `--prune`, `--backfill` and `--apply-flags`, switching
providers, and the move to system services and back. What needs a real Mac
is not run there: Full Disk Access, external drives, starting before anyone
logs in, and the Homebrew, Caddy and nginx steps. Please report anything
that differs.

## Before you start

**Hardware.** Plan for the catalogue, not the photos (Archivis only reads
your originals and never modifies them):

| | 1M photos | 3M photos, 5M faces |
|---|---|---|
| RAM for the web interface | ~4 GB | ~10 GB (16 GB machine recommended) |
| Catalogue database | ~3 GB | ~11 GB |
| Thumbnails | ~40 GB | ~120 GB |
| Models | 0.8 GB | 0.8 GB |

Put the data directory (`~/.archivis` by default) on an SSD. If your home
disk is small, point it elsewhere with `ARCHIVIS_DATA=/path` (or `--data`)
everywhere Archivis runs, including the service files below.

**Time.** Indexing on the CPU runs at roughly 0.5 photos per second per core:
about a week for 3M photos on a 10-core machine. It is incremental and
resumable: stop it any time, and the next run continues where it left off.
Later runs only look at new or changed files.

**Getting the code.** The code is at
[github.com/auteursoft/archivis](https://github.com/auteursoft/archivis).

## macOS

Apple Silicon (M1 or later) is the supported setup: everything installs with
one command and the neural engine is used automatically.

### 1. Install the tools

```sh
xcode-select --install          # C compiler (needed to build); skip if already installed
# Homebrew, if you don't have it: https://brew.sh
brew install go git
go version                      # must be 1.24 or newer
```

HEIC photos need nothing extra: macOS's built-in `sips` converts them.

### 2. Build and install

```sh
git clone https://github.com/auteursoft/archivis.git ~/src/archivis
cd ~/src/archivis
go build -o archivis ./cmd/archivis
sudo mkdir -p /usr/local/bin
sudo install -m 755 archivis /usr/local/bin/archivis
```

### 3. Download the runtime and models

```sh
archivis setup                  # ~900 MB into ~/.archivis, checksum-verified
```

**Intel Macs:** Microsoft no longer publishes ONNX Runtime for Intel Macs, so
`setup` stops at that step. Install it with `brew install onnxruntime` (it
must be version 1.29 or newer: check with `brew info onnxruntime`), then run
`archivis setup --skip-runtime`. Archivis looks in `/usr/local/lib` and
`/opt/homebrew/lib` automatically.

### 4. Allow access to your drives

macOS blocks programs from reading external drives and some folders until you
allow it, and a background service cannot show the permission prompt. Grant
access once:

1. Open **System Settings → Privacy & Security → Full Disk Access**.
2. Click **+**, press **⌘⇧G**, type `/usr/local/bin/archivis`, and add it.
3. Do the same for the Terminal app you use, for manual runs.

Rebuilding Archivis (see [Updating](#updating)) can reset this permission: if
the nightly index suddenly finds no files, remove and re-add the binary here.

### 5. First index

Tell Archivis which folders hold your photos (its *collections*), then run
the first, long index from Terminal, and keep the Mac awake while it runs
(`caffeinate -i` prevents idle sleep; close the lid only if the Mac is set to
keep running on power):

```sh
archivis roots add /Volumes/Archive1 /Volumes/Archive2
caffeinate -i archivis index
```

`archivis index` without folders indexes every collection. You can add,
move and remove collections later on the web interface's **Storage** page
(see [Collections and storage](#collections-and-storage)), or with
`archivis roots`; the nightly job (step 7) follows that list.

Interrupt it with Ctrl-C whenever you need to; running the same command again
resumes. You can start the web interface (next step) while this runs; new
photos appear in it within a minute.

**Apple Photos library.** You can index `~/Pictures/Photos Library.photoslibrary`,
or a folder containing it. Only the originals inside it are catalogued. The
library also holds Apple's own resized copies of every photo, and those are
skipped. Copies catalogued by older versions of Archivis are removed at the
end of the next index run, once each one's original is in the catalogue.
Face names, ratings, stars and places in sets given to a copy are moved to the
original first. With **Optimize Mac Storage** turned on (Photos → Settings → iCloud), many originals
are only in iCloud, and those photos are skipped until you download them.
The index log reports how many copies were kept for that reason.

**Other photo apps.** iPhoto (`.photolibrary`), Aperture (`.aplibrary`) and
Capture One catalogs (`.cocatalog`) are handled the same way: only their
originals (`Masters/`, `Originals/`) are catalogued. A Capture One session's
`CaptureOne` folders (its cache and settings) are skipped wherever they are;
the session's own photos and exports are kept. Thumbnails and previews
catalogued by older versions are removed at the end of the next index run.
Face names, ratings, stars and places in sets on one move to the photo it copies
first: one with the same perceptual hash, or one taken in the same second
by the same camera that looks alike. A copy with no such twin is removed
too, unless you named faces, rated it, starred it or put it in a set, and Apple Photos
copies with no twin anywhere
are kept, as they may be the only copy of a photo kept in iCloud. The index
log reports what was removed and kept.

### 6. Run the web interface as a service

This creates a per-user launchd agent that starts when you log in and
restarts if it stops:

<!-- ci: serve-agent (run as written by the deploy job in .github/workflows/ci.yml) -->
```sh
mkdir -p ~/Library/LaunchAgents ~/Library/Logs
cat > ~/Library/LaunchAgents/com.archivis.serve.plist <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.archivis.serve</string>
  <key>ProgramArguments</key>
  <array>
    <string>/usr/local/bin/archivis</string>
    <string>serve</string>
    <string>--addr</string><string>127.0.0.1:8088</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardOutPath</key><string>$HOME/Library/Logs/archivis-serve.log</string>
  <key>StandardErrorPath</key><string>$HOME/Library/Logs/archivis-serve.log</string>
</dict>
</plist>
EOF
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.archivis.serve.plist
open http://127.0.0.1:8088
```

Starting takes a while on a large catalogue (about 25 s per million photos)
while the search indexes load.

### 7. Index new photos every night

<!-- ci: index-agent (run as written by the deploy job in .github/workflows/ci.yml) -->
```sh
cat > ~/Library/LaunchAgents/com.archivis.index.plist <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.archivis.index</string>
  <key>ProgramArguments</key>
  <array>
    <string>/usr/bin/caffeinate</string><string>-i</string>
    <string>/usr/local/bin/archivis</string>
    <string>index</string>
    <string>--prune</string>
    <string>--apply-flags</string>
    <string>--backfill</string><string>2h</string>
  </array>
  <key>StartCalendarInterval</key>
  <dict><key>Hour</key><integer>2</integer><key>Minute</key><integer>30</integer></dict>
  <key>ProcessType</key><string>Background</string>
  <key>LowPriorityIO</key><true/>
  <key>Nice</key><integer>10</integer>
  <key>StandardOutPath</key><string>$HOME/Library/Logs/archivis-index.log</string>
  <key>StandardErrorPath</key><string>$HOME/Library/Logs/archivis-index.log</string>
</dict>
</plist>
EOF
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.archivis.index.plist
```

It indexes every collection (step 5), so a collection added on the
Storage page is indexed that night. A drive that isn't plugged in is
skipped with a warning; the others are still indexed. If the Mac is asleep
at 2:30, launchd runs the job when it wakes.

A job set up before collections existed names its folders after the
options (`<string>/Volumes/Archive1</string>`…). It still works, but it
indexes only those folders and adds back any collection removed on the
Storage page, which warns about it. To make it follow the list, delete
those lines from `~/Library/LaunchAgents/com.archivis.index.plist` (or
`/Library/LaunchDaemons/…` with `sudo`, for services started at boot) and
reload it as below (`bootout`, then `bootstrap`).

`--prune` removes photos you deleted from these folders from the catalogue,
after each complete run (so moved files are found first). It does that only
when every folder is there and not empty, before the run and after it (an
unmounted drive, or several after a restart, would look like deleted
photos), and the run read every folder and recorded every change. Otherwise
the log has an `error: not removing deleted photos` line with each reason,
nothing is removed, and the next run that sees everything catches up. A
missing copy that Photos or another photo app made is kept if you named
faces on it, rated it, starred it or put it in a set (nothing else holds
those); `archivis prune` removes it. A deleted photo's names, ratings, stars
and places in sets move to an identical photo still catalogued, if there is one. To turn it on for a service set up without it:

<!-- ci: prune-on (run as written by the deploy job in .github/workflows/ci.yml) -->
```sh
d=~/Library/LaunchAgents; dom=gui/$(id -u); s=        # agents
# d=/Library/LaunchDaemons; dom=system; s=sudo        # services started at boot
p=$d/com.archivis.index.plist
args=$($s /usr/libexec/PlistBuddy -c "Print :ProgramArguments" "$p")
if [ -n "$args" ] && ! grep -qxE ' *--?prune' <<<"$args"; then
  $s /usr/libexec/PlistBuddy -c "Add :ProgramArguments:4 string --prune" "$p"   # after "index"
  $s launchctl bootout $dom/com.archivis.index
  while $s launchctl print $dom/com.archivis.index >/dev/null 2>&1; do sleep 1; done
  $s launchctl bootstrap $dom "$p"
fi
```

Run it while the index isn't running (`launchctl print
$dom/com.archivis.index | grep state` doesn't say `running`): reloading stops
a run in progress, which picks up where it left off at 2:30. For services
started at boot ([Start at boot, with nobody
logged in](#start-at-boot-with-nobody-logged-in)), swap the comment marks on
the first two lines.

`--backfill 2h` then spends up to two hours a night scoring, with MUSIQ,
photos indexed before it was installed (see [Technical score and
MUSIQ](#technical-score-and-musiq)); new photos are scored as they are
indexed. Change `2h` to give it more or less time, or score them all at once
with `archivis quality backfill`. To add it to a job set up without it (run
it as the one above, swapping the first two lines the same way):

<!-- ci: backfill-on (run as written by the deploy job in .github/workflows/ci.yml) -->
```sh
d=~/Library/LaunchAgents; dom=gui/$(id -u); s=        # agents
# d=/Library/LaunchDaemons; dom=system; s=sudo        # services started at boot
p=$d/com.archivis.index.plist
args=$($s /usr/libexec/PlistBuddy -c "Print :ProgramArguments" "$p")
if [ -n "$args" ] && ! grep -qxE ' *--?backfill' <<<"$args"; then
  $s /usr/libexec/PlistBuddy -c "Add :ProgramArguments:4 string 2h" "$p"           # after "index"
  $s /usr/libexec/PlistBuddy -c "Add :ProgramArguments:4 string --backfill" "$p"
  $s launchctl bootout $dom/com.archivis.index
  while $s launchctl print $dom/com.archivis.index >/dev/null 2>&1; do sleep 1; done
  $s launchctl bootstrap $dom "$p"
fi
```

`--apply-flags` moves the photos admins flagged for slow storage or for
deletion to the locations you set (see [Flags and slow
storage](#flags-and-slow-storage)), after each index. Until you set a
location it moves nothing. To add it to a job set up without it (run it as
the ones above, swapping the first two lines the same way):

<!-- ci: flags-on (run as written by the deploy job in .github/workflows/ci.yml) -->
```sh
d=~/Library/LaunchAgents; dom=gui/$(id -u); s=        # agents
# d=/Library/LaunchDaemons; dom=system; s=sudo        # services started at boot
p=$d/com.archivis.index.plist
args=$($s /usr/libexec/PlistBuddy -c "Print :ProgramArguments" "$p")
if [ -n "$args" ] && ! grep -qxE ' *--?apply-flags' <<<"$args"; then
  $s /usr/libexec/PlistBuddy -c "Add :ProgramArguments:4 string --apply-flags" "$p"   # after "index"
  $s launchctl bootout $dom/com.archivis.index
  while $s launchctl print $dom/com.archivis.index >/dev/null 2>&1; do sleep 1; done
  $s launchctl bootstrap $dom "$p"
fi
```

### Managing the services

```sh
launchctl kickstart -k gui/$(id -u)/com.archivis.serve   # restart
launchctl kickstart gui/$(id -u)/com.archivis.index      # run the index now
launchctl bootout gui/$(id -u)/com.archivis.serve        # stop (it starts again at the next login)
launchctl disable gui/$(id -u)/com.archivis.serve        # keep it from starting again (undo: enable, then bootstrap)
tail -f ~/Library/Logs/archivis-serve.log ~/Library/Logs/archivis-index.log
```

### Start at boot, with nobody logged in

The agents above live in your login session: after a restart they start
only once you log in at the Mac's screen (or with Screen Sharing). A
Terminal over `ssh` is not that session, and there `launchctl` answers
`125: Domain does not support specified action`. On a Mac that serves
Archivis all the time, make them system services instead: they start at
boot and still run as you, with your catalogue and Full Disk Access.

With FileVault on, a restart still stops at the unlock screen until someone
types the password; this helps only with FileVault off.

This moves your existing agents, with any settings you added (a password
in `ARCHIVIS_AUTH`, other folders), and works over `ssh`:

<!-- ci: migrate (run as written by the deploy job in .github/workflows/ci.yml) -->
```sh
old=~/.archivis/launchagents-old; mkdir -p "$old"
for j in serve index; do
  src=~/Library/LaunchAgents/com.archivis.$j.plist
  dst=/Library/LaunchDaemons/com.archivis.$j.plist
  [ -f "$src" ] || continue
  launchctl bootout gui/$(id -u)/com.archivis.$j 2>/dev/null   # if running in a login session
  while launchctl print gui/$(id -u)/com.archivis.$j >/dev/null 2>&1; do sleep 1; done   # until it has stopped
  sudo cp "$src" "$dst"
  sudo /usr/libexec/PlistBuddy -c "Add :UserName string $(id -un)" "$dst"
  sudo /usr/libexec/PlistBuddy -c "Add :GroupName string staff" "$dst"
  sudo /usr/libexec/PlistBuddy -c "Add :EnvironmentVariables dict" "$dst" 2>/dev/null
  sudo /usr/libexec/PlistBuddy -c "Delete :EnvironmentVariables:HOME" "$dst" 2>/dev/null
  sudo /usr/libexec/PlistBuddy -c "Add :EnvironmentVariables:HOME string $HOME" "$dst"
  sudo chown root:wheel "$dst"; sudo chmod 600 "$dst"   # launchd's rule; 600 also hides a password
  mv "$src" "$old/"          # so logging in does not start a second copy
  sudo launchctl bootstrap system "$dst"
done
sudo launchctl print system/com.archivis.serve | grep -E '^[[:space:]]*(state|last exit)'
```

`HOME` tells Archivis where your catalogue is (`~/.archivis`); a system
service may start without one.

**Drives.** macOS mounts external drives when someone logs in. To mount
them at boot, so the nightly index finds them:

```sh
sudo defaults write /Library/Preferences/SystemConfiguration/autodiskmount AutomountDisksWithoutUserLogin -bool true
```

It applies from the next restart; until then, `diskutil mount Archive1`
mounts a drive by name. Network shares still need a login.

**nginx or Caddy.** The web server in front of Archivis must start at boot
too, or the site stays down until someone logs in. Started with `sudo brew
services` (as the [nginx steps](#using-it-from-other-devices) do), it is
already a system service. Started without `sudo`, it is an agent; move it:

Homebrew names the service `homebrew.mxcl.nginx` in older versions and
`sh.brew.nginx` in newer ones; this checks both:

```sh
svc=nginx    # or caddy
for p in ~/Library/LaunchAgents/{homebrew.mxcl,sh.brew}.$svc.plist; do
  [ -f "$p" ] || continue   # an agent: move it
  brew services stop $svc   # a running agent would hold ports 80 and 443 (over ssh, with nobody logged in, none is running)
  rm -f "$p"
  sudo brew services start $svc
done
ls /Library/LaunchDaemons/{homebrew.mxcl,sh.brew}.$svc.plist 2>/dev/null   # one listed: it starts at boot
sudo launchctl list | grep -i "$svc"                                        # and is loaded there
```

With nginx, the certificate renewal in root's crontab runs without a login
as well.

**Managing them** takes `sudo` and `system/` in place of `gui/$(id -u)/`:

```sh
sudo launchctl kickstart -k system/com.archivis.serve   # restart
sudo launchctl kickstart system/com.archivis.index      # run the index now
sudo launchctl bootout system/com.archivis.serve        # stop (it starts again at the next boot)
sudo launchctl disable system/com.archivis.serve        # keep it from starting again (undo: enable, then bootstrap)
```

To change a setting, edit `/Library/LaunchDaemons/com.archivis.serve.plist`
with `sudo` (`sudo /usr/libexec/PlistBuddy …`, as above), then load it
again: `sudo launchctl bootout system/com.archivis.serve`, wait until `sudo
launchctl print system/com.archivis.serve` no longer finds it (`bootout`
returns before Archivis has stopped, and loading it sooner fails with
`5: Input/output error`), then `sudo launchctl bootstrap system
/Library/LaunchDaemons/com.archivis.serve.plist`. For the password, the
[HTTPS steps](#using-it-from-other-devices) give the commands for both
kinds of service. The logs stay in `~/Library/Logs`.

To go back to agents, turn each service back into an agent, then log in at
the Mac. The agents are made from the services as they are now, so a
password set since the move (`ARCHIVIS_AUTH`) comes back with them; the
copies in `~/.archivis/launchagents-old` are from before the move and may
lack it.

<!-- ci: rollback (run as written by the deploy job in .github/workflows/ci.yml) -->
```sh
for j in serve index; do
  dst=/Library/LaunchDaemons/com.archivis.$j.plist
  src=~/Library/LaunchAgents/com.archivis.$j.plist
  [ -f "$dst" ] || continue
  sudo cp "$dst" "$src"; sudo chown "$(id -un):staff" "$src"; chmod 600 "$src"
  /usr/libexec/PlistBuddy -c "Delete :UserName" "$src"
  /usr/libexec/PlistBuddy -c "Delete :GroupName" "$src"
  /usr/libexec/PlistBuddy -c "Delete :EnvironmentVariables:HOME" "$src"
  sudo launchctl bootout system/com.archivis.$j
  while sudo launchctl print system/com.archivis.$j >/dev/null 2>&1; do sleep 1; done   # until it has stopped
  sudo rm "$dst"
done
grep -c ARCHIVIS_AUTH ~/Library/LaunchAgents/com.archivis.serve.plist   # 1 if you use a shared password
```

## Ubuntu

Tested on Ubuntu 24.04; 22.04 works the same way. These steps run Archivis
under your own account, with the catalogue in `~/.archivis`.

### 1. Install the packages

```sh
sudo apt update
sudo apt install -y build-essential git curl sqlite3 \
                    libheif-examples libheif-plugin-libde265
```

`libheif-plugin-libde265` is what decodes HEIC photos from iPhones. Ubuntu
does not install it with `libheif-examples`, and without it every HEIC file
fails with "Unsupported codec".

### 2. Install Go

Ubuntu's own `golang-go` package is too old (Archivis needs Go 1.24 or newer).
Install the official release:

```sh
curl -LO https://go.dev/dl/go1.24.7.linux-amd64.tar.gz     # use linux-arm64 on ARM machines
sudo rm -rf /usr/local/go && sudo tar -C /usr/local -xzf go1.24.7.linux-amd64.tar.gz
echo 'export PATH=$PATH:/usr/local/go/bin' >> ~/.profile && source ~/.profile
go version
```

### 3. Build and install

```sh
git clone https://github.com/auteursoft/archivis.git ~/src/archivis
cd ~/src/archivis
go build -o archivis ./cmd/archivis          # ~3 minutes the first time
sudo install -m 755 archivis /usr/local/bin/archivis
```

### 4. Download the runtime and models

```sh
archivis setup                               # ~900 MB into ~/.archivis, checksum-verified
```

**NVIDIA GPU (optional, untested):** run `archivis setup --cuda` instead, and
add `--provider cuda` to the `index` command. This needs the CUDA 12 and
cuDNN 9 runtime libraries installed. If anything goes wrong, the CPU build
always works.

### 5. Mount your photo drives at fixed paths

So that the nightly index always finds them, mount the drives at the same
place on every boot. Find each drive's UUID with `lsblk -f`, create a mount
point with `sudo mkdir -p /mnt/archive1`, and add a line to `/etc/fstab`:

```
# ext4
UUID=1234-abcd  /mnt/archive1  ext4   ro,nofail,x-systemd.device-timeout=10s  0  2
# exFAT (drives shared with a Mac or Windows)
UUID=5678-ef01  /mnt/archive2  exfat  ro,nofail,uid=1000,gid=1000,x-systemd.device-timeout=10s  0  0
```

`ro` mounts read-only: Archivis never changes a photo, so indexing, search
and the web interface work the same, and the drive is protected. Leave `ro`
out for a drive whose photos you will flag for slow storage or for deletion:
the nightly `--apply-flags` (step 7) moves those files off the drive, and
can't from a read-only one. They stay, the log lists them each night, and
a move that fails holds `--prune` back (see [Flags and slow
storage](#flags-and-slow-storage)). Leave it out too if you turn on
[writing names into sidecars](#writing-the-names-given-here-into-sidecars),
which puts `.xmp` files beside the photos. `nofail` lets the machine boot
when a drive is unplugged. Then run `sudo mount -a`.

### 6. Run the web interface as a service

```sh
sudo tee /etc/systemd/system/archivis.service >/dev/null <<EOF
[Unit]
Description=Archivis web interface
After=network.target local-fs.target

[Service]
User=$(id -un)
Environment=ARCHIVIS_DATA=$HOME/.archivis
EnvironmentFile=-/etc/archivis.env
ExecStart=/usr/local/bin/archivis serve --addr 127.0.0.1:8088
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
EOF
sudo systemctl daemon-reload
sudo systemctl enable --now archivis
```

It listens on `127.0.0.1:8088` only. To use it from other devices, see
[Using it from other devices](#using-it-from-other-devices).

### 7. Index: first run and every night

One service does the indexing; a timer starts it nightly:

```sh
sudo tee /etc/systemd/system/archivis-index.service >/dev/null <<EOF
[Unit]
Description=Archivis index
After=local-fs.target

[Service]
Type=oneshot
User=$(id -un)
Environment=ARCHIVIS_DATA=$HOME/.archivis
Nice=10
IOSchedulingClass=idle
ExecStart=/usr/local/bin/archivis index --prune --apply-flags --backfill 2h
EOF

sudo tee /etc/systemd/system/archivis-index.timer >/dev/null <<EOF
[Unit]
Description=Index new photos nightly

[Timer]
OnCalendar=*-*-* 02:30
Persistent=true

[Install]
WantedBy=timers.target
EOF
sudo systemctl daemon-reload
sudo systemctl enable --now archivis-index.timer
sudo systemctl start --no-block archivis-index   # start the first (long) index now
```

Before starting it, tell Archivis which folders hold your photos (its
*collections*); the job indexes every one of them, and you can add, move
and remove them later on the web interface's **Storage** page (see
[Collections and storage](#collections-and-storage)):

```sh
ARCHIVIS_DATA=$HOME/.archivis archivis roots add /mnt/archive1 /mnt/archive2
```

A service set up before collections existed names its folders at the end
of the `ExecStart` line. It still works, but it indexes only those and adds
back any collection removed on the Storage page, which warns about it:
delete them from `/etc/systemd/system/archivis-index.service`, then run
`sudo systemctl daemon-reload`.

The first index runs in the background and survives logging out; if it is still
running at 2:30 the timer does not start a second copy. A drive that isn't
mounted is skipped with a warning.

`--prune` removes photos you deleted from these folders from the catalogue,
but only when every folder is there and not empty (an unmounted drive's
mount point is empty), before the run and after it, and the run read every
folder and recorded every change; otherwise the log says why, nothing is
removed, and the next run that sees everything catches up. To add it to a
service set up without it:

```sh
grep -q 'archivis index --prune' /etc/systemd/system/archivis-index.service ||
  sudo sed -i 's|archivis index |archivis index --prune |' /etc/systemd/system/archivis-index.service
sudo systemctl daemon-reload
```

`--backfill 2h` spends up to two hours a night scoring, with MUSIQ, photos
indexed before it was installed (see [Technical score and
MUSIQ](#technical-score-and-musiq)). To add it:

```sh
grep -q -- '--backfill' /etc/systemd/system/archivis-index.service ||
  sudo sed -i 's|archivis index |archivis index --backfill 2h |' /etc/systemd/system/archivis-index.service
sudo systemctl daemon-reload
```

`--apply-flags` moves the photos admins flagged for slow storage or for
deletion to the locations you set (see [Flags and slow
storage](#flags-and-slow-storage)); until you set one it moves nothing. To
add it:

```sh
grep -q -- '--apply-flags' /etc/systemd/system/archivis-index.service ||
  sudo sed -i 's|archivis index |archivis index --apply-flags |' /etc/systemd/system/archivis-index.service
sudo systemctl daemon-reload
```

### Managing the services

```sh
systemctl status archivis archivis-index
journalctl -u archivis-index -f          # indexing progress, one line a minute
journalctl -u archivis -f                # web interface log
sudo systemctl restart archivis
sudo systemctl stop archivis-index       # pause indexing; start it again to resume
```

## Using it from other devices

The web interface listens on the machine itself only (`127.0.0.1`), so
nothing is exposed until you choose one of these:

**SSH tunnel (simplest, encrypted, no configuration).** From your laptop:

```sh
ssh -N -L 8088:127.0.0.1:8088 you@photo-server
```

then open <http://127.0.0.1:8088> on the laptop.

**Your home network, with a password.** (Once you create
[accounts](#accounts), they replace this shared password.) Store the
password where only root can read it (it then never appears in the process
list or the service file):

```sh
echo 'ARCHIVIS_AUTH=yourname:a-long-password' | sudo tee /etc/archivis.env >/dev/null
sudo chmod 600 /etc/archivis.env
sudo sed -i 's/--addr 127.0.0.1:8088/--addr 0.0.0.0:8088/' /etc/systemd/system/archivis.service
sudo systemctl daemon-reload && sudo systemctl restart archivis
sudo ufw allow from 192.168.0.0/16 to any port 8088 proto tcp   # if ufw is enabled
```

On macOS, put the same value in the serve plist instead
(`<key>EnvironmentVariables</key><dict><key>ARCHIVIS_AUTH</key><string>yourname:a-long-password</string></dict>`),
change `127.0.0.1:8088` to `0.0.0.0:8088`, `chmod 600` the plist, and restart
the agent.

The password is sent unencrypted over plain HTTP, so use this only on a
network you trust. For anything else use the SSH tunnel or HTTPS.

**HTTPS with Caddy (Ubuntu).** `sudo apt install caddy`, keep Archivis on
`127.0.0.1:8088`, set the password as above, and replace
`/etc/caddy/Caddyfile` with:

```
photos.example.com {
	reverse_proxy 127.0.0.1:8088
}
```

then `sudo systemctl reload caddy`. Caddy obtains a certificate
automatically when the name points at the machine. On a home network without
a public name, use a local name with `tls internal` inside the block.
If you use a different proxy, it must pass the original `Host` header
through (Caddy does by default). Otherwise Archivis refuses label changes as
cross-site requests.

**HTTPS with Caddy (macOS), reachable from anywhere.** For a domain that
already points at your home connection. Caddy obtains and renews a free
certificate itself.

1. On your router, forward **both** port 80 and port 443 to the Mac. Caddy
   needs 80 to prove it owns the domain (and to redirect to HTTPS), and 443
   serves the site.
2. Give Archivis a password first, before Caddy makes it reachable. Keep
   it on `127.0.0.1:8088`, so it is reachable only through Caddy. Use a
   long random password: the shared login has no lockout after failed
   attempts.

   <!-- ci: password-agent (run as written by the deploy job in .github/workflows/ci.yml) -->
   ```sh
   pw=$(openssl rand -base64 24); echo "password: $pw"     # note it down
   plist=~/Library/LaunchAgents/com.archivis.serve.plist
   /usr/libexec/PlistBuddy -c "Add :EnvironmentVariables dict" "$plist" 2>/dev/null
   /usr/libexec/PlistBuddy -c "Delete :EnvironmentVariables:ARCHIVIS_AUTH" "$plist" 2>/dev/null
   /usr/libexec/PlistBuddy -c "Add :EnvironmentVariables:ARCHIVIS_AUTH string yourname:$pw" "$plist"
   chmod 600 "$plist"
   launchctl bootout gui/$(id -u)/com.archivis.serve       # a restart alone keeps the old settings
   while launchctl print gui/$(id -u)/com.archivis.serve >/dev/null 2>&1; do sleep 1; done   # until it has stopped
   launchctl bootstrap gui/$(id -u) "$plist"
   for i in $(seq 150); do   # starting takes about 25 s per million photos
     code=$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8088); [ "$code" != 000 ] && break; sleep 2
   done; echo "$code"                                     # must print 401
   ```

   If you have already moved Archivis to [system services that start at
   boot](#start-at-boot-with-nobody-logged-in), the plist is elsewhere and
   needs `sudo`:

   <!-- ci: password-daemon (run as written by the deploy job in .github/workflows/ci.yml) -->
   ```sh
   pw=$(openssl rand -base64 24); echo "password: $pw"     # note it down
   plist=/Library/LaunchDaemons/com.archivis.serve.plist
   sudo /usr/libexec/PlistBuddy -c "Add :EnvironmentVariables dict" "$plist" 2>/dev/null
   sudo /usr/libexec/PlistBuddy -c "Delete :EnvironmentVariables:ARCHIVIS_AUTH" "$plist" 2>/dev/null
   sudo /usr/libexec/PlistBuddy -c "Add :EnvironmentVariables:ARCHIVIS_AUTH string yourname:$pw" "$plist"
   sudo launchctl bootout system/com.archivis.serve       # a restart alone keeps the old settings
   while sudo launchctl print system/com.archivis.serve >/dev/null 2>&1; do sleep 1; done   # until it has stopped
   sudo launchctl bootstrap system "$plist"
   for i in $(seq 150); do   # starting takes about 25 s per million photos
     code=$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8088); [ "$code" != 000 ] && break; sleep 2
   done; echo "$code"                                     # must print 401
   ```

   Go on only if that prints `401`. Anything else (`000`, `200`) means
   Archivis is not running with the password yet: check the commands above
   and `launchctl print gui/$(id -u)/com.archivis.serve` (`sudo launchctl
   print system/com.archivis.serve` for a system service) before starting
   Caddy, or the site would be published without a password.
3. Then install Caddy and point it at Archivis:

   ```sh
   brew install caddy
   cat > "$(brew --prefix)/etc/Caddyfile" <<'CADDY'
   photos.example.com {
   	reverse_proxy 127.0.0.1:8088
   }
   CADDY
   brew services start caddy
   ```

   If Caddy cannot bind ports 80 and 443, or Archivis runs as
   [system services](#start-at-boot-with-nobody-logged-in) (started without
   `sudo`, Caddy waits for a login after a restart), stop the agent and
   start Caddy as a system service instead:

   ```sh
   brew services stop caddy        # the agent would keep ports 80 and 443, and start again at login
   sudo brew services start caddy
   ```

   Allow incoming connections if macOS asks.
4. From outside your network (a phone off Wi-Fi, say), check that a password
   is required, then log in with a browser:

   ```sh
   curl -s -o /dev/null -w '%{http_code}\n' https://photos.example.com   # expect: 401
   ```

Things to know:

- **One shared login.** Anyone with the password can do everything: view
  every photo, download the originals, name and relabel people, flag photos
  to be moved to slow storage or deleted, and change the settings, the
  models and the storage paths. The user name you
  choose is recorded with each aesthetic rating. For several people, use
  [accounts](#accounts) instead: each person signs in with their own
  password and role, failed sign-ins are limited, and the shared password
  stops working.
- **Stay awake.** The web interface is a per-user agent, so it runs only
  while you are logged in. Locking the screen keeps it running; after a
  restart, log in again (automatic login would leave the Mac open to anyone
  who can reach it), or [start it at boot](#start-at-boot-with-nobody-logged-in)
  so no login is needed. Stop the Mac sleeping (System Settings → Energy).
- **Without opening ports.** Tailscale or a Cloudflare Tunnel give encrypted
  remote access with nothing forwarded on the router.

**HTTPS with nginx (macOS or Ubuntu).** If you already run nginx, or
prefer it to Caddy. Archivis stays on `127.0.0.1:8088`, and nginx, on the
same machine, serves HTTPS and passes requests to it. Forward ports 80 and
443 on your router to the machine. As with Caddy, give Archivis a password
or [accounts](#accounts) before nginx makes it reachable, and check that
`curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8088` prints
`401` (with a shared password and with accounts alike; `200` means neither
is set).

1. Install nginx and certbot:

   ```sh
   brew install nginx certbot                                  # macOS
   sudo apt install nginx certbot                              # Ubuntu
   ```

   The configuration folder is `$(brew --prefix)/etc/nginx/servers/` on
   macOS and `/etc/nginx/sites-enabled/` on Ubuntu; below it is written
   `CONF`. Certificate challenges are served from a folder written `WEBROOT`:
   use `$(brew --prefix)/var/www` on macOS and `/var/www/html` on Ubuntu.

2. Serve port 80 first, so certbot can prove you own the name. Save as
   `CONF/archivis.conf` (replace `photos.example.com` and `WEBROOT`):

   ```nginx
   server {
       listen 80;
       server_name photos.example.com;
       location /.well-known/acme-challenge/ { root WEBROOT; }
       location / { return 301 https://$host$request_uri; }
   }
   ```

   Then start or reload nginx and get the certificate:

   ```sh
   sudo nginx -t && sudo brew services restart nginx           # macOS
   sudo nginx -t && sudo systemctl reload nginx                # Ubuntu
   sudo certbot certonly --webroot -w WEBROOT -d photos.example.com
   ```

3. Add the HTTPS server to the same file:

   ```nginx
   server {
       listen 443 ssl http2;
       server_name photos.example.com;
       ssl_certificate     /etc/letsencrypt/live/photos.example.com/fullchain.pem;
       ssl_certificate_key /etc/letsencrypt/live/photos.example.com/privkey.pem;

       client_max_body_size 200m;   # search by photo accepts uploads up to 200 MB (RAW files)

       location / {
           proxy_pass http://127.0.0.1:8088;
           proxy_set_header Host              $host;
           proxy_set_header X-Forwarded-Proto $scheme;
           proxy_set_header X-Forwarded-For   $proxy_add_x_forwarded_for;
           proxy_read_timeout 300s;
       }
   }
   ```

   and reload nginx as in step 2. (nginx 1.25 and later warn that
   `listen … http2` is deprecated; it still works, or write `listen 443 ssl;`
   with `http2 on;` on the next line.)

   The three headers matter:
   - **`Host`**: nginx otherwise sends `127.0.0.1:8088`. Archivis then
     refuses every change (naming people, rating, signing in) as a
     cross-site request.
   - **`X-Forwarded-Proto`**: sign-in cookies are marked Secure only when
     Archivis knows the browser used HTTPS.
   - **`X-Forwarded-For`**: failed sign-ins are limited per address, so
     Archivis needs the browser's address, not nginx's. It believes these
     headers only from a proxy on the same machine.

4. Renew the certificate automatically. On Ubuntu the certbot package
   already does this; add a hook so nginx picks up the new certificate:

   ```sh
   echo 'systemctl reload nginx' | sudo tee /etc/letsencrypt/renewal-hooks/deploy/nginx >/dev/null
   sudo chmod +x /etc/letsencrypt/renewal-hooks/deploy/nginx
   ```

   On macOS, run `sudo crontab -e` and add:

   ```
   17 3 * * * /opt/homebrew/bin/certbot renew -q --deploy-hook "/opt/homebrew/bin/nginx -s reload"
   ```

   (On an Intel Mac, `/opt/homebrew` is `/usr/local`.)

5. From outside your network, check that a password is required:

   ```sh
   curl -s -o /dev/null -w '%{http_code}\n' https://photos.example.com   # expect: 401
   ```

## Backups

Your originals are untouched, and the models and thumbnails can be
recreated. What can't be recreated is the database: every name you have
given, every face you have confirmed, and every aesthetic rating you have
given (with the models and profiles trained from them), along with the
stars, flags and sets, the accounts and the settings. Back it up; this is
safe while Archivis is running:

```sh
sqlite3 ~/.archivis/archivis.db ".backup '/path/to/backups/archivis-$(date +%F).db'"
```

To restore, stop the services, copy a backup to `~/.archivis/archivis.db`,
and start them again.

To back up automatically every night (keeping 30 days), run `crontab -e` and
add this line. In a crontab `%` means "new line", so it must be written `\%`
as below; copied without the backslashes, the job silently never runs.

```
17 4 * * * mkdir -p "$HOME/archivis-backups" && /usr/bin/sqlite3 "$HOME/.archivis/archivis.db" ".backup '$HOME/archivis-backups/archivis-$(date +\%F).db'" && find "$HOME/archivis-backups" -name 'archivis-*.db' -mtime +30 -delete
```

Point `archivis-backups` at another disk if you can. Time Machine and most
backup tools also work, but a `.backup` copy is guaranteed to be consistent.

### Checking your photos (fixity)

A photo can go bad on a drive without anyone noticing until they open it
(a failing disk, "bit rot"). Archivis catalogued each photo with a
fingerprint of its whole content, and can read the files again and compare:

```sh
archivis verify              # up to 1000 photos, those checked longest ago (or never) first
archivis verify --for 2h     # for up to two hours, however many photos (--limit N to cap them too)
archivis verify --all        # every photo
archivis verify --collection /Volumes/Archive1   # only the photos below one folder
archivis verify status       # how much is checked, what failed, photos with only one copy
```

- A photo whose size and date are as catalogued but whose content is not
  is reported as **corrupted** (and the command fails). Restore it from a
  backup while the backup still has it.
- `verify` can run while an index does (it does not take the index's
  lock, since a long run would hold the nightly index off; `index
  --verify` gives its lock up before it checks files, for the same
  reason). A check is
  recorded for a photo only while the catalogue still holds it as it was
  when verify listed it: one the index catalogued again or moved meanwhile
  is checked by the next run, as it is catalogued then.
- A corrupted photo stays corrupted when it is indexed again as it is
  (`index --force`, its date touched, its folder renamed): the catalogue
  then holds the fingerprint of the damaged file, and that is no check
  passed. It is cleared when a check finds the content first catalogued
  again, that is, once you have restored it. Corrupted photos are checked
  first in every run, so the next one clears it. It is the damaged file
  that is marked (its record in the catalogue; under a new folder name,
  its name and date), not what it now holds: another photo whose own
  content that is stays sound, even one with the same date.
- If you changed the photo yourself with a tool that kept its date, it is
  not damaged, but Archivis can't tell. Index its folder again with
  `--force`, then say so: `archivis verify accept /path/to/photo.jpg`. The
  file is read once more, and from then on is checked against what it
  holds now. If an index catalogued the photo again while it was read,
  nothing is accepted and the command says so: run it again. Accepting
  one file says nothing of another damaged the same way: that one stays
  a failure until it is restored or accepted itself.
- A photo that is there, with its size and date as catalogued, and can't
  be read (a failing drive, usually) is a failure as well: the command
  fails, and `verify status` and the photo's page say that it could not be
  read, and why. Check the drive, and restore the photo from a backup if
  it stays so. It is tried again first in every run.
- A photo edited since it was indexed (its size or date changed) is not a
  failure: the next index reads it again.
- A missing photo, or one on a drive that isn't plugged in, is skipped and
  checked another time. It doesn't count toward the 1000 (or `--limit`):
  those are photos read.
- Photos catalogued by an early version of Archivis have a fingerprint of
  their size and their first and last 64 KiB only. Those can be compared
  by that much and no more, so damage in the middle of the file would not
  show: `verify`, `verify status` and the photo's page count them apart
  ("size and edges only"), not as checked. The index gives a photo a
  fingerprint of its whole content when it reads it again
  (`archivis index --force`).

Add `--verify 30m` to the nightly index (see [Index new photos every
night](#7-index-new-photos-every-night)) to check a slice every night: the
whole archive is covered every few weeks. The photo's page says when its
content was last checked. If a photo is found corrupted or can't be read,
or if checking can't be done or recorded (the catalogue can't be written,
say), the index run ends with an error after everything else, so the job's
log shows it.

**Only one copy.** The photo's page also says whether another file with
the same content is catalogued (on another drive or folder). The **Copies**
filter (`archivis list --copies one`) lists photos with no other copy
catalogued: if your backups don't cover a drive, those are the photos that
a failure would lose (*more than one*, `--copies many`, lists the rest). Archivis can't see your backups, so a photo listed
may still be in one. A link to a photo's file (symbolic or hard) inside an
indexed folder is catalogued as a photo too: the photo's page looks at the
disk and doesn't count it as a copy, but the **Copies** filter,
`--copies` and the count in `archivis verify status` go by the catalogue
alone, and there a photo with a link to it counts as having another copy.

## Accounts

A shared password suits one person. For several people, give each their own
account; the shared `ARCHIVIS_AUTH` password then stops working, and
everyone signs in with their own name and password. On the server:

```sh
archivis users add-admin yourname        # asks for a password (at least 12 characters)
```

That takes effect at once, even with the web interface running. Then invite
people from the **Users** page (top right, for admins): enter a name and
role, and send the link it shows. Each link works once, for 7 days; the
person chooses their own password with it. Or from the server:

```sh
archivis users invite ann --role editor --url https://photos.example.com
```

Roles:

| role   | can |
|--------|-----|
| viewer | browse, search, search by photo, rate photos, star and flag photos, make sets of their own |
| editor | also name people, fix face labels, rename, merge and delete people, match faces again, download originals |
| admin  | also invite people and manage accounts, decide flags, name albums, and use the Settings, Models and Storage pages |

On the Users page an admin can change a role, make a password-reset link,
sign someone out of every device, disable an account (which signs it out
at once) and enable it again, and revoke an invitation not yet used. There
is always at least one active admin. Locked out? On the
server, `archivis users password yourname` sets a new password, and
`archivis users list` shows everyone and any pending invitations. The rest
can be done there too: `archivis users role NAME ROLE`, `users reset NAME`
(a link to choose a new password), `users disable NAME`, `users enable
NAME` and `users signout NAME`.

How it is protected:

- Passwords are stored as Argon2id hashes, never in the clear.
- Sign-ins last 30 days, in a cookie that scripts on a page cannot read. The
  cookie is sent only over HTTPS when the site is served that way (directly
  or through Caddy on the same machine).
- The database holds only hashes of sign-in and invitation tokens, so a copy
  of a backup cannot be used to sign in.
- After 10 failed sign-ins for a name, or 20 from one address, within 15
  minutes, further attempts wait. A name that does not exist takes as long
  to refuse as a wrong password.
- Forms and changes from other websites are refused, and pages cannot be
  embedded in other sites.

Use accounts over HTTPS (see above). Over plain HTTP, passwords and
sign-in cookies cross the network unencrypted.

## Settings

Catalogue-wide options are on the **Settings** page (top right, for admins;
for everyone the server admits when there are no accounts), or from the
server:

```sh
archivis settings                    # list them
archivis settings set burst_gap 5    # frames up to 5 s apart form one burst
archivis settings set scene_gap 20      # shots up to 20 min apart are one scene (0-120, default 10)
archivis settings set stack_bursts off   # show every shot on the Photos page
archivis settings set stack_hamming 6    # stack only shots more alike (0-16, default 10)
archivis settings set similar_clip 95    # stack only shots that look more alike (80-99, default 93; 0: off)
```

`burst_gap` takes 1 to 60 seconds (3 by default), and `archivis settings
get NAME` shows one setting. Three more are explained where they are used:
`match_threshold` and `match_margin`, which decide when a face is named
automatically ([The Models page](#the-models-page)), and `sidecars`
([Writing the names given here into
sidecars](#writing-the-names-given-here-into-sidecars)).

**Stacks.** On the Photos page, alike shots of one scene show as one card:
the best shot, with the number of shots on it. A scene is one camera's
shots, each taken within the scene gap (10 minutes) of the last, so a run
of shots of one view over several minutes, and the RAW and JPEG of each,
stack together, while a shot of something else in between stays apart. A
shot joins a stack when it looks like the best shot: their visual (CLIP)
embeddings are at least `similar_clip` percent alike (93 by default), which
a subject shot again a little reframed still is, or their perceptual hashes
are within `stack_hamming` bits (which also covers shots not yet visually
analysed). The embedding sees only the middle square of a frame, so looks
alone stack only shots of the same shape, no wider than 2:1, taken with a
camera named in their metadata; panoramas and photos without a camera stack
by their hashes only. The card's page lists the others. A filter that leaves
out a stack's best shot shows the other shots that match. Text search
shows each stack once. Set `scene_gap 0` to stack only frames of one burst,
as before; turn stacking off on the Settings page, or with
`stack_bursts off`.

Settings saved before scenes stacked kept the old similarity default, 6:
they now read as 10 until saved again. A similarity set to anything else
is kept.

### Technical score and MUSIQ

The technical score blends archivis's own measurements (focus, exposure,
noise and the rest) with **MUSIQ**, Google Research's image-quality model,
which `archivis setup` downloads (about 110 MB). Together they agree with
people's ratings far better than the measurements alone: Spearman 0.77
against 0.63 on 2,000 photos neither saw in training (see VALIDATION.md). Without MUSIQ installed, the technical score is the
measurements' rating, as before.

New photos are scored as they are indexed. Photos indexed before MUSIQ was
installed need each file read again, about a second of processor time per
photo (more for RAW files), several at once (`--workers`, half the cores
by default): roughly a day for 250,000 photos on an 8-core Mac. The
nightly `--backfill 2h` does two hours' worth each night; the command does
them all:

```sh
archivis quality                       # how many are scored, how many not
archivis quality backfill              # score the rest now (resumable; Ctrl-C to stop)
archivis quality backfill --for 3h     # or for at most 3 hours
```

It takes the index lock, so it doesn't run alongside an index: if one is
running, it says so and stops. While it runs, the nightly index can't start
either and waits for the next night, so give a long backfill `--for` to end
before 2:30, or let that night's index be skipped. A photo's file that is missing (an unmounted drive) is skipped
and tried again next time, and one whose read stalls (a hung network
drive) is left behind within a minute of the time limit, so the backfill
never holds up the night's index. Each photo's technical and overall scores update
as it is scored; bursts, stacks and album covers follow on the next regroup.

### Bursts and duplicates

**Duplicates** are sets of the same picture: identical images (the same
perceptual hash) anywhere in the catalogue, and the highly similar shots of
one scene that stack (see Stacks above). An identical copy of a stacked shot
joins its stack's set. Each album has **Photos · Bursts · Duplicates** tabs:
the Bursts and Duplicates pages limited to that album and its subfolders,
with the album's filters.

After updating to this version, the groups are worked out again once, in
the background, by the new rule (as after changing a setting); until then
the pages show the previous grouping and say so.

The **Bursts** and **Duplicates** pages read groups that are worked out once
and stored, so they open quickly however large the catalogue. An index run
works them out when it finishes. A running `archivis serve` does it when it
starts, at once after a setting they depend on changes (the burst gap, the
scene gap or either similarity), and otherwise at most every 30
minutes while new photos arrive. On a first run this takes about a minute
per million photos, in the background. While it runs, the pages say so and
show the previous grouping. Pages keep working, and naming faces is not
held up.

```sh
archivis groups              # up to date, or not
archivis groups rebuild      # work them out now
```

### Albums

**Albums** browses your photos by folder. It starts from the folders you
index, plus one **iPhone** album that holds every Apple Photos library.
Open a folder to see its subfolders at the top. Below them is every photo
in that folder and in all its subfolders. These photos have the Photos
page's filters, sorts and search.

Folder counts and covers (each folder's best photo) are worked out along
with the bursts, at the same times. That takes about 5 s per million
photos, and a run with nothing changed writes nothing. Until the first run
finishes, the page says so.

Albums starts from the collections (see [Collections and
storage](#collections-and-storage)). Each index run given folders also
records them.

```sh
archivis roots add /Volumes/Archive ~/Pictures
archivis roots                       # the folders Albums starts from
archivis roots remove /Volumes/Old   # stop indexing and showing one; its photos stay catalogued
```

Quote a path that has spaces (`"/Volumes/G-RAID Shuttle XL/Sync"`). Without
quotes, the shell splits it into several folders.

**Names.** A top-level album can show a name of your choosing instead of
its folder's name. Admins set it under **Album names** on the Albums page.
Without accounts, anyone the server admits can. From the command line:

```sh
archivis roots name "/Volumes/G-RAID Shuttle XL/Sync/_photo_stage" "Photo stage"
archivis roots name iphone "Phones"                    # the iPhone album
archivis roots name "/Volumes/G-RAID Shuttle XL/Sync/_photo_stage" ""   # back to the folder's name
```

The folder's path stays visible on the album's page and when you hover over the card.

**Order.** Album cards sort by name (the default), by **newest photo**, or
by **average score**. Newest photo uses the latest date of any photo in the
folder or its subfolders. Average score is the mean overall score of the
photos below that have one. Undated and unscored albums go last. Each card
shows both figures. The chosen order carries into subfolders, and it is
separate from the sort of the photos below.

After upgrading, the folders are worked out once more in the background,
to add those dates and scores.

**Filters on the album list.** The Albums page has the Photos page's filters
and sorts. With any filter set (beyond leaving memes out) or a photo sort
chosen, the list shows only the albums that hold matching photos. Each card
shows its best match, and with a photo sort the cards follow that photo's
order; without one, "Albums by" still orders them. An album opened from a
filtered list opens filtered, and its subfolders are narrowed the same way.
The way back (the "Albums" link and the folders above) returns to the
filtered list, even after you change or clear the filters inside the album.

**Sort, and the filters under Advanced.** On Photos, Albums, Bursts,
Duplicates and set pages the form shows **Sort** alone. The filters are
under **Advanced**. It opens by itself while any filter is set, so a filter
at work is never hidden, and says how many are set.

**Help where the words appear.** The **?** beside Sort says in a line each
what every option of the menu sorts by, an aesthetic profile's among them. **Badges ?** at the end of the form
says what the marks on photos mean: the number (the overall score) and
*soft*, *exposure*, *cast* and *JPEG*, with what sets each off. Both open
on hover, on a tap and on keyboard focus; Escape, a second press or a
click elsewhere closes them. A line about something measured (a score,
focus, colour, faces, each badge) links to its section of the **Scores**
page. Best match, Albums in their order, Newest and Oldest are explained
in their line alone and link nowhere.

**The filters under Advanced** are **Overall**, **Focus**, **Exposure**,
**Colour cast**, **Compression** and **Aesthetic** (the least score a photo
may have, or the most cast or compression); **Faces** (with people, one
person, groups of three or more, no people); **Person**; **Category**;
**Starred only**; **My flag**; **B&W** (only, or left out); **Source** (see
[Memes and screenshots](#memes-and-screenshots)); **Copies** (see [Checking
your photos](#checking-your-photos-fixity)); **Years** (from and to);
**Camera** and **Path** (text they contain); and **Words** and **Keyword**
(see [What the files say about
themselves](#what-the-files-say-about-themselves)). **Reset** clears them.
On the command line, `list`, `search` and `export` take most of them as
flags (`--min-focus`, `--faces`, `--mono`, `--year-from` and the like;
`archivis list -h` shows them all).

**The Sort menu** has **Best overall**, **Best technical**, **Most
aesthetic**, **Sharpest**, **Most colourful**, **Newest**, **Oldest**,
**Most faces** and **Worst first (cull)**. A search adds **Best match**, the
album list **Albums in their order**, and each aesthetic profile **Most
aesthetic (its name)** (see [Profiles](#profiles-more-than-one-taste)). On
the command line it is `--sort`.

### Stars

Star a photo you like with the star on its card, or beside its path on the
photo's page. **Starred** (in the menu) lists your starred photos, and the
**Starred only** filter narrows any page to them, Albums included.

With accounts, each account's stars are its own: no one else sees them, and
viewers can star too. Without accounts, everyone the server admits shares
one list.

### What the files say about themselves

Photographers' tools write a photo's title, caption, keywords, rating and
more into the file or a sidecar beside it. Archivis reads them and shows
them on the photo's page under **From the file**:

- **What:** title, headline, caption, keywords, rating (or rejected),
  colour label, place (location, city, state, country), creator and named
  faces (Metadata Working Group regions, as Lightroom and digiKam write
  them).
- **From where:** XMP embedded in the file (JPEG, TIFF and raw files such
  as CR2, NEF, ARW and DNG, HEIC, PNG); IPTC in JPEGs, for what the XMP
  lacks; and XMP sidecars: `NAME.xmp` (Lightroom, Capture One, Photo
  Mechanic keep it for a raw file, and the JPEG shot with it shares it),
  then the photo's own `NAME.EXT.xmp` (darktable, digiKam) over it. Where
  they differ, a sidecar wins over what is in the file, and the photo's
  own over the shared one. The page says which of them it read.
- **When:** each index reads them for new, changed, copied and moved photos,
  and again for an unchanged photo whose sidecar appeared, changed or went.
  A sidecar read within two seconds of being saved is read once more by the
  next index, in case it was saved again just then.
  Photos catalogued before this release are read once you run:

  ```sh
  archivis meta backfill            # all of them; --for 2h to stop after two hours
  ```

  In JPEGs and TIFF-based raw files (CR2, NEF, ARW, DNG, …) it reads only
  the part that holds this, not the image; other files are searched up to
  their first 4 MB. It can run while the web interface is up; run it again
  to continue where it stopped. It says how many photos it could not read
  (files not found, as when a drive is not mounted; files or sidecars that
  can't be read; files changed since they were catalogued, which the next
  index reads) and how many are left, and names the first with its reason.
  Those wait for the next run; the command does not fail for them.

**Finding photos by them:** the **Words** filter finds photos whose title,
headline, caption, keywords or place contain every word typed; **Keyword**
finds one keyword exactly (any case), and suggests the keywords your files
carry. A keyword on a photo's page links to its photos. From the terminal:

```sh
archivis list --keyword protest --words "paris march"
archivis meta keywords            # every keyword, with how many photos carry it
archivis meta show IMG_0001.jpg   # what one file says, read now
```

Archivis never changes your photos, or what their files say. Named faces in
the files are shown, but not yet used to name faces in Archivis.

#### Writing the names given here into sidecars

Off unless you turn it on. Then the people you name in Archivis go into the
photos' XMP sidecars, so that Lightroom, digiKam, Photo Mechanic, and
whoever has the photos after Archivis, see who is in them:

```sh
archivis settings set sidecars on   # or Settings, on the web interface
archivis sidecars write --dry-run   # what would be written
```

- **What:** each name given to a face by hand (not automatic matches,
  which are guesses), as a face region (the Metadata Working Group's,
  which Lightroom and digiKam read) and as a keyword (which nearly every
  tool shows).
- **Where:** the sidecar a photo already has; else `NAME.xmp` beside a raw
  file (as Lightroom, Capture One and Photo Mechanic name it) and
  `NAME.EXT.xmp` beside others (as digiKam and darktable do). A JPEG
  shot alongside a raw file leaves `NAME.xmp` to the raw file. One
  sidecar is never written for two photos: where two photos of one name
  (`a.jpg` and `a.png`) would both have `NAME.xmp`, or it is another
  photo's own (`X.NEF.xmp`, beside `X.NEF` and its export `X.NEF.jpg`),
  each one's names go into its own `NAME.EXT.xmp`. Names written into
  such a `NAME.xmp` before, while the photo was the only one of its name,
  move to the photo's own sidecar at the next index; a name that two
  photos are both recorded as having written there is left in it, and
  listed. Nothing is written inside a photo app's library.
- **When:** each index writes the sidecars whose names changed since it
  last wrote them; `archivis sidecars write` does it now. A sidecar that
  another program has saved since (its size, date or content are no
  longer those Archivis left) is looked into as well: if Archivis's names are no
  longer in it they are written again, and if they are it is left as
  that program saved it. While the setting is on, the photo's page says
  what was written, and when.
- **What is kept:** the photos are never changed, and the rest of a
  sidecar is kept as it is. Where a sidecar names a face, or a person,
  already, its name stands and Archivis's is not written (the index log
  lists those). Face areas are written on the photo as stored, as the
  MWG guidelines say, with its Exif orientation undone.
- **Taking them out again:** turn the setting off, then run `archivis
  sidecars remove`. Archivis takes out only what it wrote, and deletes a
  sidecar it made that then holds nothing (and nothing anyone else added:
  a comment, say). A name it wrote that you corrected in another program
  since (Ada to Ada Lovelace) is the file's own from then on: it is kept,
  by a remove and by the next write.

**Another program's sidecar is never written over.** A new sidecar is put
in place only where none is (an empty one is not none: another program
may be writing it just then, so it is left alone and listed as not
written now). One that is there is moved aside to a hidden
name beside it, checked to be the file read, and only then replaced (or,
emptied, removed). If another program saved it meanwhile, its file is put
back, or, if its place was taken again in the meantime, kept beside it
under that hidden name, and the index log says where. Nothing is written
that time, and it is tried again at the next index. Two things can't be
avoided: for a moment while a sidecar is replaced, it isn't there (a
program reading it just then finds none), and power lost at that moment
leaves it aside (as `.NAME.xmp.archivis-old-NNN`), which the next index
puts back before writing, and says so in its log. The new sidecar is put
in place whole: as a hard link, or, on a disk without hard links (exFAT),
by a rename that never replaces a file. Only where the system has no such
rename either is it written at its name, and power lost just then leaves
an empty file, or half of one, there: the next index puts your sidecar
back in its place all the same, and keeps half a file beside it as
`.NAME.xmp.archivis-cut-short-NNN`. Only a file that can be read as XMP is
put back as the sidecar; any other hidden file that holds something stays
where it is, and the log names it. What a run cut short left behind and
nothing needs (the temporary file a new sidecar was written to,
`.NAME.xmp.archivis-NNN`, and empty files under the hidden names above)
is removed once it is a day old, when an index next comes to a photo
with names in that folder, and the log says what was removed.

**Who can read them:** a new sidecar gets its photo's permissions, so the
names written beside a photo are no more readable than the photo itself;
its owner can always write it, also beside a read-only photo. A sidecar
that is read-only is not changed: it is listed as not written now.

### Sets

A set is photos you put together by hand, from any folder or collection:
a trip that spans two drives, the picks for a book, a story. **Sets** (in
the menu) lists them; a set's page shows its photos with the Photos page's
filters, sorts and search (alike shots are not stacked there, and memes
and screenshots put in a set show unless the filter hides them).

- **Adding photos:** on a photo's page, the **Sets** box has a button for
  each of your sets (lit when the photo is in it; click again to take it
  out) and a field to start a new one. Below a page of photos (Photos,
  an album, a search, Starred, Flagged), **Add the photos on this page to** adds
  them all to a set, or to a new one: a name typed for a new set makes
  that set, whichever button (or Enter) sends the form, and the page then
  says what was done.
- **Changing a set:** on its page, **Change this set…** renames it,
  shares it, takes photos out (tick them) or deletes it. Photos taken out,
  or in a deleted set, stay in the catalogue.
- **Who sees what:** with accounts, a set is its owner's, and private until
  they share it. A shared set is seen by everyone, and changed only by its
  owner. Admins see every set (others' private ones in a section of their
  own) and can change any: share or unshare, rename, change, delete.
  Viewers can make sets too, as with stars. Without accounts, everyone the
  server admits sees and changes every set.
- **Sets made before accounts:** a set made before the first account was
  created is no account's. Once there are accounts, everyone still sees it
  (the Sets page lists it under **From before accounts**), admins change
  it, and the forms that add photos offer it to admins only. To hand one
  to an account, run `archivis sets give SET --user NAME` on the server:
  it is theirs from then on, and private unless it was shared (`archivis
  sets share SET on` shows it to everyone again).
- A photo deleted from its folder that has an identical copy still
  catalogued passes its place in sets to that copy, like names and stars.
- A set keeps its number, and no later set gets the number of a deleted
  one. A page left open on a set that has since been deleted changes
  nothing; if a page says it is out of date, reload it.

From the command line, the server sees and changes every set:

```sh
archivis sets                                   # every set: number, name, photos, owner, sharing
archivis sets create "Book picks" --user alice  # (with accounts, --user is needed: the set's owner)
archivis sets add "Book picks" 1234 5678        # photo ids: the number in a photo page's address (/photo/1234)
archivis sets remove "Book picks" 5678          # take photos out (sets rename and sets delete: the set itself)
archivis sets share "Book picks" on
archivis sets give "Old picks" --user alice     # hand a set to an account (one made before accounts, say)
archivis export --set "Book picks" --limit 0 --copy ~/Desktop/book   # the set's photos, from every collection
```

`list` and `export` stop at 100 photos unless `--limit` says otherwise;
`--limit 0`, as here, takes the whole set.

### Collections and storage

The **Storage** page (top right, for admins) is where the folders Archivis
indexes, its *collections*, are listed and changed, along with the
locations flagged photos are moved to. The same can be done on the server
with `archivis roots` and `archivis flags`. Paths change: a drive mounted
under another name, a collection copied to a bigger disk, a full drive
replaced. Each of those has its own action, which keeps everything people
gave the photos.

**Collections.** For each one the page shows its path, its name in Albums,
how many photos it holds, and whether it is there now.

- **Add** takes a folder that exists, apart from the other collections,
  the storage locations and Archivis's data folder. The nightly index
  picks it up, or press **Index now**. A collection can't be added
  while an index or `flags apply` is running, here or with
  `archivis roots add FOLDER` (it says so; try again afterwards).
- **Index now** runs `archivis index --only FOLDER` on the server in the
  background. It catalogues what the nightly job does: every index run
  without `--only` records its `--exclude`, `--min-bytes`, `--no-faces`
  and `--no-match`, and a run with `--only` uses them for any of these it
  is not given, so a folder the job excludes stays out (its log says
  which options it took). Until an index has run without `--only` on this
  version, it uses the defaults. The page shows its progress (the log is in
  `~/.archivis/logs/index-now.log`) and its result. One runs at a time; if
  the nightly index is running, it stops at once and says so.
- **Change… → It is now at** moves a collection: give its new path. The
  page first checks up to 200 of its photos, picked at random, at the new
  path (same size), reads 20 of those to check they are the same files,
  and shows what it found. Once you confirm, every photo is re-pointed
  there, keeping its names, ratings, stars, flags and scores; nothing is
  copied. A photo deleted from the collection before is restored into it
  where it is now, and the Moved list shows its new path. A sidecar
  Archivis wrote names into is known beside its photo there (move or copy
  the sidecars with the photos): it is not written again, and the
  photo's page still says what was written, and when. If fewer than
  80% are found, or any read is another file of the
  same size, it asks you to confirm again. The next index then reads each
  relocated photo once (as long as copying it would take) to confirm it is
  the same file: one that is gets its date noted and nothing more. A
  photo catalogued by an early version is known by its size and its first
  and last 64 KiB only, and is confirmed by those, as when its file is
  moved. Where the file found has another date than the photo's had (a
  copy that did not keep dates) and the old file is still at the old
  path, the two are compared whole, and one that differs is not taken for
  the photo: so after such a copy, run the index before you remove the
  old one. One
  that isn't is never taken for the photo: the file found is catalogued as
  a new photo, without the old one's names, ratings, stars or flags, and
  the old photo goes back to its old path in the catalogue with all of
  them. It is then outside any collection, as after **Stop indexing**. The
  index log names both paths, and `index --prune` removes nothing on that
  run. A relocated collection holds the same files, so the file found was
  damaged on the way or changed since: `archivis verify` reports it as
  corrupted until you put it right from a backup or accept it
  (`archivis verify accept`), unless it is another catalogued photo, moved
  or copied there. So moving a collection anyway, onto files that differ,
  loses
  nothing and hands nothing to another picture. Until a photo is
  confirmed, no flagged file is moved for it, no names are written into
  (or taken out of) a sidecar beside it, `archivis meta backfill` does
  not read it, and no prune removes it: if
  its file was not copied to the new path, it may still be at the old
  one. `index --prune` and `archivis prune` say how many such photos they
  kept; copy the files over and the next index finds them. It refuses a
  folder where photos are already catalogued (indexed there already: let
  the nightly index recognise the moved files instead). From the command
  line:
  `archivis roots relocate [--dry-run] [--force] OLD NEW`.
- **Stop indexing** removes the collection from the list. Its photos stay
  in the catalogue as they are (`archivis prune FOLDER` removes them).
  While they are catalogued, its folder, and any folder in it, can't be
  set as a storage location.
- Names in Albums can be set here too.

**Storage locations.** Each kind, **slow storage** and **delete**, has one
location that files go to, and keeps those used before. Setting a folder
does one of three things:

- If the folder holds that location's `.archivis-storage` file, it is the
  same storage, moved or mounted elsewhere (a drive renamed, or its files
  copied to a new disk with the marker file). The location is re-pointed
  there, with every photo catalogued in it and the sidecars Archivis
  wrote beside them, and every deleted photo's file recorded in it: a
  restore finds it there.
- If it holds the file of a location of the other kind that is no longer
  in use (the delete location before, set for slow storage now), it is that
  storage too, taken over for this kind with its file: one location, not
  two. Slow storage used before with photos still catalogued in it (or a
  stopped move's file) can't become the delete location, and the other
  kind's location in use is refused, where it is or mounted elsewhere. A
  copy of its file in another folder, while it still has its own, is not
  it, and is replaced.
- Any other folder (a new, empty drive when the old one is full) becomes
  where files go from now on. The location before stays listed under
  **Used before**: its photos stay where they are, still marked *in slow
  storage*. **Forget** drops one once no catalogued photo is left in it,
  and no deleted photo's file or unfinished move: a restore looks for
  those there
  (`archivis flags forget FOLDER`; `archivis flags locations` lists them).
  A new drive mounted at the very path of the old one is refused while
  photos are catalogued in the old one: they would count as being in the
  new drive. Mount the old drive elsewhere and set it there first (its
  photos follow it), then set the new drive. If only the marker file was
  lost and the photos are still there, setting the folder again gives it
  a new one.

Archivis never moves files between locations itself: copy them, then set
the folder (with the marker file among them, the photos follow). A photo
already in a location used before that is flagged slow storage again is
moved to the current one.

A path can't be changed while an index or `flags apply` is running: the
page says so, and you try again afterwards.

**Who may change them.** With accounts, admins. Without accounts, anyone
the server admits can look, but only a browser on the server itself (not
through a proxy), or one past the `--auth` password, can change a path: a
path set here decides what is indexed and shown. On the server, open the
page as `http://localhost:8088` or `http://127.0.0.1:8088`: under any
other name for the machine the page can only be looked at, since a page
of another site can make its own name lead to the server.

### Flags and slow storage

Every photo has three small buttons, **K**, **S** and **D**, on its card
(point at it), and the same three in words on its page: **Keep**, **Slow
storage** and **Delete**. On a photo's page the keys `k`, `s` and `d` set them and `x`
clears. Click the lit button to clear a flag. **Flagged** (in the menu)
lists what you flagged, and the **My flag** filter narrows any page.

A flag is the account's own, like a star, and viewers can flag too. It
moves nothing by itself:

- With accounts, only what an **admin** flags is acted on. Everyone else's
  flags are suggestions: they wait on the admins' **Flags** page (top
  right) under *To decide*, with who flagged what, until an admin gives the
  photo a flag of their own (one click, or *Accept* for a whole page where
  the suggestions agree). If two admins flag a photo differently, nothing
  is moved until they agree.
- Without accounts there is one shared list, and it decides.

The Flags page also lists what is decided and waits to be moved, what was
moved (from where to where, and on whose decision), and the two locations
with whether each is ready.

**Set the two locations** on the **Storage** page, or on the server:

```sh
archivis flags set-cold /Volumes/Cold/archivis      # where "slow storage" photos go
archivis flags set-delete /Volumes/Cold/to-delete   # where "delete" photos go
archivis flags                                      # what waits, and whether the locations are ready
```

Each must be an existing folder apart from the folders you index (indexing
would catalogue the moved files again) and from the other locations,
including those used before (see [Collections and
storage](#collections-and-storage) for changing a location later). A
symbolic link is followed first: the folder it leads to is what is checked
and saved. On macOS, the cold drive needs Full Disk Access like the others
(step 4). A location can't be set while an index or `flags apply` is
running (it says so; try again afterwards): a run goes on using the
location it checked.

An unplugged drive leaves an empty folder where it was mounted, on the
system's own disk, and files must not be moved into that. Three things
guard against it:

- Setting a location leaves a small `.archivis-storage` file in it, holding
  a code the catalogue remembers. Nothing is moved to a folder without that
  file, or with another's. It is checked again before every file, so a
  drive unplugged halfway stops the rest. A drive mounted under another
  name is found by that file: set its new path and the photos follow. A
  new drive is set like any new folder.
- A folder on the same disk as the system, your home folder or the
  catalogue is refused when you set a location (plug the drive in first).
  If the folder really belongs on that disk, say so:
  `archivis flags set-delete --on-system-disk ~/archivis-to-delete`, or
  tick **It belongs on the server's own disk** on the Storage page.
- A location that later turns up on the system's disk is not used, unless
  it was set with `--on-system-disk`.

A location must also stay apart from the folders you index: if you later
index a folder that holds it (or is inside it), nothing is moved there
until one of the two changes, and `archivis flags` says so.

**The files move** when the server applies the flags: after each nightly
index (`--apply-flags`, in the job above), or now:

```sh
archivis flags apply --dry-run     # list what would move
archivis flags apply               # move it
archivis flags apply --only delete # one kind alone (or --only cold)
```

- A file keeps its folders under the location, below the indexed folder's
  name: `/Volumes/Archive1/2024/trip/a.NEF` goes to
  `/Volumes/Cold/archivis/Archive1/2024/trip/a.NEF`. Where two collections'
  folders have the same name, or the photo is in no collection, its whole
  path is kept below the location instead. Its `.xmp` and `.AAE` sidecars
  go with it; one that another photo of the same name shares (`a.xmp`
  beside `a.NEF` and `a.JPG`) is copied, so both keep it.
- **Slow storage:** the photo stays in the catalogue at its new path,
  marked *in slow storage*. It still shows in searches and on its page when
  that drive is unplugged, with its thumbnail (and its larger preview, if
  the page was opened before); only the original needs the drive.
- **Delete:** the file is moved to the delete location and the photo leaves
  the catalogue. Nothing is erased: look through that folder, then empty it
  yourself. Names, ratings and stars a person gave the photo pass to an
  identical copy, if one is still catalogued, and are kept for a restore.
  So are its places in sets.
- **Restore:** on the Flags page, under *Moved*, **Restore** asks for a
  deleted photo back (`archivis flags restore ID`; `archivis flags deleted`
  lists them), and **Take back** withdraws a restore asked for (`archivis
  flags restore --cancel ID`). The server moves the file back where it was on its next run,
  with the sidecars that went with it. That is `archivis flags apply`, or
  the nightly index with `--apply-flags`, which does it before indexing, so
  the photo is back that night.
  - Once it is catalogued again, its named faces (found again by their
    place in the photo), ratings and stars come back, and so do its keep
    and slow-storage flags, with their dates. Flags for deletion do not:
    restoring the photo takes that decision back, and the next run would
    delete it again. It is back in the sets it was in; a set deleted
    meanwhile is not made again. A judgement left out of training comes
    back left out, as it was, and a named face you kept on the Models page
    is still kept once it has its name back. A named face not
    found then (an index with `--no-faces`, say) keeps its name waiting:
    the photo reads *restored, names to come*, and the face is named when
    an index that reads the photo again (`archivis index --force`) finds
    it. A name goes back to its person, whatever they are called by then;
    a person you removed meanwhile is not made again: the face stays
    unnamed, and the index log, `archivis flags deleted` and the Moved
    list say so.
  - A file you copy back yourself, anywhere, gets them too, when the next
    index catalogues it: it is known by its content. Elsewhere than at
    its own place, not while a restore of it is asked for (it is then
    expected at its own place), and not while an identical copy is still
    catalogued: that copy was passed them when the photo was deleted, and
    a restore does not give them a second time. At its own place it gets
    them whether or not a restore is asked for. `flags apply` itself
    calls one you put back there moved back only once its copy is gone
    from the delete location; while a copy is still there it moves
    nothing and says so, and that copy is yours to remove. Its sidecars
    are taken from the delete location through real folders only, as the
    file would be. Put back over
    the file of another photo catalogued at its place since, it comes
    back onto that record.
  - A photo deleted from slow storage goes back to the collection it came
    from (slow storage is never indexed, so it could not be catalogued
    there).
  - What was given is kept while the file is in the delete location, and
    for 90 days after it has gone from there (once you empty the folder);
    then `flags apply`, or the nightly index with `--apply-flags`, forgets
    it. A restore asked for is never forgotten; take it back to let it go.
    Nor is what was given for a file in a delete location used before:
    that folder is not looked at, so its files are not taken for gone.
    Names still to come are not forgotten while their photo is catalogued.
  - The file goes back only inside a collection that is there (not an
    unplugged drive's empty mount point), and never onto another file. An
    empty folder below the collection is taken for such a mount point too
    when the catalogue holds photos in it (their files would be there if
    the drive were): nothing is put into it, or into new folders below
    it, until it holds something again. A folder the delete left empty
    (the photo was the only one in it) is not one, and the photo goes
    back into it. Nor does it go back to a
    place where another photo has been catalogued since, even with that
    one's file away: put that file back, or `archivis prune` its folder.
    It is moved back only from the delete location as it is set now,
    through real folders (never through a link put in their place): for
    a photo still in a delete location used before, set that folder as
    the delete location again first (where its drive is mounted now: it
    is found by its marker file, and its deleted photos follow it).
    A restore that can't be done yet stays asked for, and the log says
    why.
  - A file that does not have the content its photo was catalogued with
    (changed with its size and date kept, before it was deleted or since)
    is not moved back: what was kept belongs to the photo as catalogued.
    Take the restore back and copy the file back yourself; it is then
    catalogued as a new photo.
    One exception: a photo that `archivis verify` found corrupted before
    it was deleted is moved back as the file it is, with what it was
    given, and verify goes on reporting it until it is put right from a
    backup or accepted.
- A file is moved only if it is still the one that was indexed (same size
  and date, checked before the move and again on the moved file) and
  nothing is at its destination. Nothing there is ever replaced, even a
  file that appears at the last moment. Between drives it is copied, the
  copy is checked against the original and against the catalogue's
  fingerprint, and only then is the original removed. A photo inside an
  Apple Photos, iPhoto, Aperture or Capture One library is never moved:
  remove it in that app. Anything left where it was is listed in the log
  with the reason.
- A photo already in slow storage that is then flagged **Delete** keeps
  the same folders in the delete location
  (`/Volumes/Cold/to-delete/Archive1/2024/trip/a.NEF`).
- A photo already in slow storage that is flagged **Slow storage** again
  is not moved: it is where it was asked to be, so the run clears its
  flags and says how many photos that was.
- A run that is killed while copying between drives can leave a partial
  file named like `a.NEF.archivis-moving-123456` in the location. It is
  never used or removed by a later run; delete it.
- With `index --prune --apply-flags`, a night on which the flags can't all
  be applied (a location's drive is unplugged, or a move fails) prunes
  nothing: a file that was moved but not recorded must not be taken for a
  deleted one. Pruning resumes once the flags apply cleanly.
- Before a file is touched, the move is noted in the catalogue. If a run
  is cut short (a shutdown), the next one finishes the move from that
  note, or puts the file back if its flag has changed since. A file that
  merely sits at a destination, with no such note, is never taken for a
  photo's, however alike, and neither is a hard link to the photo's own
  file: the log says to remove it.
- Between drives, a run cut short after the copy was in place and before
  the original was removed leaves the file in both places. The next run
  removes that copy (only if the move was noted, and copy and original
  both still match the catalogue) and moves the file again, or just
  removes the copy if the flag has changed.
- If a move that was cut short can be neither finished nor undone (the
  file is no longer at the destination, or was changed there, or the
  photo's own drive is unplugged), the photo is listed as an error on
  every run and nothing is pruned, until you settle it: put the file back
  where it was, or, if it is really gone, run `archivis prune FOLDER` on
  its folder yourself.
- Folders below a location must be real folders. A symbolic link among
  them is not followed: the photo stays where it is and the log says
  which link to remove.
- A flag changed while files are being moved counts: the decision is
  checked again before each file and once more as the catalogue is
  updated, and a file already moved for a flag that has changed is put
  back.

To bring a photo back from slow storage, move its file back by hand to
where it was (the Flags page's *Moved* list has both paths); the next index
recognises it. A photo in the delete location is best brought back with
**Restore** (above). Moved back by hand to where it was, it is catalogued
again by the next index with what it was given, as described there; a
rating that passed to an identical copy stays with that copy alone.

### Memes and screenshots

The Photos, Albums, Bursts and Duplicates pages leave out memes and
screenshots unless you ask for them; a set's page shows the ones put in the
set. The **Source** filter offers:
- no memes or screenshots (the default);
- everything;
- camera photos;
- saved images;
- memes & screenshots.

The heading says when memes are hidden. From the command line, use
`--source photos|camera|saved|memes`; without it, the command line lists
everything.

**How a photo's source is worked out:**
- A photo whose metadata names a camera is a **camera photo**, whatever it
  shows. A phone's own photos count too.
- Anything else (sent through a messaging app, downloaded, screenshotted)
  is a **saved image**, unless its CLIP embedding looks like a meme, a
  social media post, a news or sports graphic, a quote card or a screenshot.
  Then it is a **meme or screenshot**.

**Apple Photos libraries.** Inside an Apple Photos library, Archivis also
reads which photos Photos itself calls screenshots. It reads them from the
library's `database/Photos.sqlite`, opened read-only, and needs macOS 10.15
or later. Those photos are memes and screenshots whatever they look like.
Archivis checks this after each index run, when `archivis serve` starts,
and after `archivis retag`.

In a test with 126 made-up memes and screenshots and 80 real phone photos
stripped of their metadata, 115 of the memes were hidden and 2 of the photos
were. Hidden photos are never lost: choose "everything" or "saved images" to
see them.

New photos are sorted as they are indexed. Photos catalogued before
upgrading are sorted from their stored embeddings, with no re-analysis:
- by `archivis serve` when it starts, in the background;
- or by the next index run.

Until then they show. `archivis retag` sorts every photo again.

## Teaching it your taste

Rate photos on their pages in the web interface (or say the aesthetic score
is too high or too low). Once you have given 20 or more judgements, run:

```sh
archivis aesthetic train     # fits, tests on held-out judgements, adopts it only if better
archivis aesthetic models    # every model used, its blend weight and how it was evaluated
```

A photo several people judged is held out whole: a model is never tested
on a photo it has seen someone's judgement of. This takes seconds, plus
about 30 s per million photos to score them with the new model. The web interface shows the new scores straight away; there
is no need to restart it. With accounts, every account can rate, viewers
too: someone invited only to rate needs no more than a viewer account,
which can neither name people nor open originals. Their judgements count in
training as anyone's do, and the check below finds a rater who pulls the
model the wrong way. With accounts (or a password) on the web
interface, each person's judgements are recorded under their name; `--rater NAME`
trains on one person's judgements only (also those of a rater left out
of everyone's training, below; with [profiles](#profiles-more-than-one-taste),
those they gave for the general taste). `train` and `use` don't run while an index does (they say so and
stop: run them again when it has finished; `train --dry-run` works
meanwhile), since the indexer would keep scoring
new photos with the previous models. To go back to an earlier model:
`archivis aesthetic use eva-ridge`. IDs can be shortened to any unique
prefix.

### Profiles: more than one taste

"Aesthetic" means one thing to a photojournalist and another to a
magazine's picture editor. A **profile** is a named taste beside the
general one. Each profile has:

- its own blend of the aesthetic models. It starts as a copy of the
  general blend, so a new profile scores photos as the general taste does
  until its blend is changed;
- its own score for every photo, kept beside the general score and shown
  under it on the photo's page. New photos are scored for every profile as
  they are indexed, and a change of blend scores every photo again from
  its stored embedding;
- its own judgements. A rating or verdict is given for one profile, and
  each profile is checked, and has judgements left out, by itself.

```sh
archivis aesthetic profile add Photojournalism                 # named photojournalism from then on
archivis aesthetic profile assign pat photojournalism --move   # pat's ratings go there, with those pat gave before
archivis aesthetic profiles                                    # each profile's blend, judgements and raters
archivis aesthetic suspects --profile photojournalism          # check that profile's judgements, among themselves
archivis aesthetic use --profile photojournalism ID[=WEIGHT]...
archivis aesthetic train --profile photojournalism --dry-run   # how a model fitted to its judgements would do
archivis aesthetic train --profile photojournalism             # save it; it joins the profile's blend if better
archivis list --sort aesthetic:photojournalism                 # the photos by that profile's score
```

Which profile a judgement belongs to is said in two ways:

- **By rater.** `profile assign RATER PROFILE` (or the Models page) sends
  everything that person rates from then on to the profile. `--move` takes
  there what they gave until now, judgements left out of training left out
  still. `profile assign RATER general` sends their ratings back to the
  general taste.
- **By choice.** Once there is a profile, the photo page asks *Judging
  for*, with the rater's own profile chosen. A verdict (too low, about
  right, too high) is about the score of the profile chosen. One person
  can rate the same photo for two profiles; each keeps its own.

A profile is a group whose taste differs on purpose. So a photojournalist
rating for the photojournalism profile is no longer found to pull the
general taste the wrong way: `aesthetic suspects` and **Check the
feedback** compare the judgements given for one profile with each other,
against that profile's blend. `exclude --rater NAME --profile PROFILE`
leaves a rater out of that profile alone, and `excluded --profile PROFILE`
lists what is left out of it. A judgement's ID belongs to the taste it was
given for: `exclude ID --profile PROFILE` leaves one of the profile's out,
and an ID given for another taste is refused, with the command for it.

**Training a profile.** `aesthetic train --profile PROFILE` (or **Train**
on the profile's Models page) fits a model to the judgements given for
that profile. It is tested as any trained model is: on judgements held out
from fitting, against the profile's blend as it stands. It joins the
profile's blend only if it predicts them clearly better (`--force` adds it
anyway). Then every photo's score for the profile is worked out again from
its stored embedding. The general blend and score stay as they are, and
without `--profile`, `aesthetic train` fits the general taste's model from
the judgements given for the general taste alone: judgements given for a
profile no longer pull it. The model is named after the profile
(`photojournalism-…`), or after the profile and the rater with `--rater`.

**Sorting by a profile.** Each profile adds a choice to the Sort menu,
after Most aesthetic: **Most aesthetic (Photojournalism)** lists photos by
that profile's score, highest first, on Photos, Albums, Bursts, Duplicates
and set pages and in a search. A photo the profile has no score for (one
without an embedding) comes last. On the command line it is `--sort
aesthetic:PROFILE` for `list`, `search` and `export`. Until a profile's
blend is changed or a model is trained for it, its order is the general
one's.

`profile add` doesn't run while an index does, like `use`. `profile remove
NAME` removes a profile no judgement was given for; one with judgements
stays until they are sent elsewhere.

### The Models page

The **Models** page (top right, for admins; without accounts, anyone the
server admits, as Settings) shows which models learn from people and
which do not, and does the above from the browser.

- **Aesthetic score**, which learns from ratings and verdicts:
  - how many photos each person judged;
  - the blend, where you tick models in or out and set their weights
    (going back is ticking the earlier ones again);
  - **Evaluate** (a dry run), **Train** (adds the model if it is clearly
    better, or always with the box ticked) and **Check the feedback**;
  - **Profiles**: add one, say whose ratings are given for it (and move
    there the ones they gave until now), and remove one no judgement was
    given for. With profiles, links at the top of this part switch it
    between the general taste and each profile: the blend, Evaluate and
    Train, the feedback, the check and what is left out are then that
    profile's own.
- **People**, whose auto-labelling learns from faces named by hand:
  - how many faces are named and how many are labelled automatically;
  - the two match settings: how alike a face must be (45% by default),
    and how far ahead of the next person (8 points). They are also
    `archivis settings set match_threshold|match_margin`, and the nightly
    index and `archivis people match` follow them;
  - **Match again**.
- **Fixed models** (CLIP, MUSIQ, face detection) are listed with how to
  change what can be changed: categories are prompts in
  `categories.txt`, then `archivis retag`.

Training, changing the blend and matching run in the background, one at a
time, and the page shows how they went. Training, the blend, matching and
adding a profile don't run while an index does, as on the command line:
the page says so, and you try again when it has finished (an index run
matches at its end anyway). Evaluate and Check the feedback change
nothing, and run meanwhile.

**Feedback that pulls the models the wrong way.** A misnamed face, or one
person's slip or very different taste, teaches the models a mistake. The
page lists:

- **Faces that may be misnamed.** These are named faces that look unlike
  the person's other named ones, or that would match someone else. Each
  shows how many faces were auto-labelled because they look like it:
  auto-labelling matches against the most unlike of each person's named
  faces, so one misnamed face spreads. You can take the name off, give it
  to the person it looks like (offered where the face would match someone
  else), or keep it (it is not listed again while named the same,
  also after its photo is indexed again or the person is merged into
  another).
  If the face has been named someone else since the page was loaded,
  or its photo has been indexed again and the face is not where it was,
  the buttons change nothing and the page says so. Then **Match again**. On the server: `archivis people suspects`, `people
  unlabel FACE_ID`, `people keep FACE_ID`.
- **Judgements**, after **Check the feedback**:
  - ratings far from what everyone else's judgements predict for that
    photo (a model fitted without them, as training tests models);
  - photos two people rated four or more points apart;
  - raters whose judgements make a model *worse* at predicting everyone
    else's. Such a rater has a taste of their own; they can still have
    a model trained on theirs alone (`--rater NAME`). Leaving a rater
    out is offered only when the others together have more judgements
    than that rater. Otherwise (you with 300 judgements, a guest with
    30) the page and `aesthetic suspects` say that tastes differ, with
    the numbers, and recommend nothing.

  **Leave it out** takes a judgement (that rater's every judgement of that
  photo so far) or a rater out of training. It stays on record under *Left
  out of training*, with who left it out, and **Take back** restores it.
  If the rater has judged the photo again since the check, nothing is
  left out and the page says so (as `aesthetic exclude` does): check
  again. A judgement the rater gives after one was left out counts, and
  the photo is then no longer listed as left out; **Take back** from a
  page loaded before then takes nothing back and says so (as `aesthetic
  include` does).
  Train again afterwards. On the server: `archivis aesthetic suspects`,
  `aesthetic exclude ID... | --rater NAME`, `aesthetic include …`,
  `aesthetic excluded`.

`archivis models` sums all of this up on the command line.

## Dependencies and fallbacks

Everything Archivis depends on has a copy in the auteursoft GitHub
organization. If an original disappears or changes, Archivis keeps
building and setting up.

- **Downloaded files.** These are the ONNX Runtime, the face models, the
  CLIP models, MUSIQ and the camera test files. Each has a copy in the
  [`deps` release](https://github.com/auteursoft/archivis/releases/tag/deps).
  `archivis setup` tries the original first, then the copy, and checks
  every file against its pinned SHA-256 either way. So a missing original,
  or one replaced by something else, falls back on its own.
  `tools/samples/fetch.sh` does the same for the test files.
- **Repositories.** `tools/deps/repos.txt` lists each one and what it is
  used for. Each is forked into auteursoft by `tools/deps/fork.sh`. Run it
  once, and again from time to time to sync the forks and copy new
  version tags:

  ```sh
  tools/deps/fork.sh           # needs a GitHub CLI that may create repositories in auteursoft
  tools/deps/fork.sh --check   # which forks exist
  ```

- **Go modules.** proxy.golang.org keeps every published version even if
  its repository is deleted, so builds keep working. If you need the
  forks anyway:

  ```sh
  tools/deps/use-forks.sh                    # every module, at the versions go.mod pins
  tools/deps/use-forks.sh golang.org/x/image # or just one
  tools/deps/use-forks.sh --undo
  ```

- **GitHub Actions** used by CI. If one goes, change its `uses:` line to
  `auteursoft/<name>@<same version>`.

The documentation site is the exception: the Python packages it is built
with (`docs/requirements.txt`, each pinned with its hashes) and the
`setup-python` action of its CI job are not in `tools/deps/repos.txt`, so
they are neither copied nor watched. Archivis itself builds, sets up and
runs without them.

A weekly job (`.github/workflows/deps.yml`) keeps the copies complete. It
fails, naming what went, when an original file, repository or Go module
stops answering. So a loss shows up while the copies still have it. Each
copied file keeps its own licence, which the release notes list. The
InsightFace models are for non-commercial research use only.

## Updating

If you cloned the code from its earlier home (the `photodex-go` branch of
`auteursoft/DoFISaC`), point your copy at the new repository once:

```sh
cd ~/src/archivis
git remote set-url origin https://github.com/auteursoft/archivis.git
git fetch origin && git checkout -B main origin/main
```

Then, and for every later update:

```sh
cd ~/src/archivis
git pull
go build -o archivis ./cmd/archivis
sudo install -m 755 archivis /usr/local/bin/archivis
archivis setup                       # fetches anything new; skips what's already there
```

Then restart the web interface, so it runs the new version:

```sh
# Ubuntu
sudo systemctl restart archivis
# macOS, services started at login (steps 6 and 7)
launchctl kickstart -k gui/$(id -u)/com.archivis.serve
# macOS, services started at boot (Start at boot, with nobody logged in)
sudo launchctl kickstart -k system/com.archivis.serve
```

It loads its search indexes before it answers, so for a minute or so pages
don't load (nginx or Caddy answer 502). Once it is ready it logs the version
it runs, which should match the one you installed:

```sh
archivis version
tail -n 3 ~/Library/Logs/archivis-serve.log   # Ubuntu: journalctl -u archivis -n 3
```

The nightly index needs nothing: each run starts the installed `archivis`.
To index now, start it without `-k` (`launchctl kickstart
gui/$(id -u)/com.archivis.index`, with `sudo` and `system/` for services
started at boot; on Ubuntu `sudo systemctl start --no-block
archivis-index`): `-k` would kill a run in progress. On macOS, check Full
Disk Access afterwards (step 4). If you also changed a service's settings,
`kickstart` keeps the old ones: load it again as in [Start at boot, with
nobody logged in](#start-at-boot-with-nobody-logged-in).

Catalogue changes are applied automatically when Archivis opens it; nothing
needs re-indexing unless the release notes say so. When `archivis setup`
adds MUSIQ (the technical score's learned half), photos indexed before it
keep their technical score until MUSIQ scores them: add `--backfill 2h` to
the nightly job ([macOS](#7-index-new-photos-every-night),
[Ubuntu](#7-index-first-run-and-every-night)), or run `archivis quality
backfill` to do them all at once. A release with a new
built-in aesthetic model adds it next to the old one, and it scores your
photos from their stored embeddings. Earlier scores, and models you
trained, are kept. After the release that reads what files say about
themselves (titles, captions, keywords: [What the files say about
themselves](#what-the-files-say-about-themselves)), run `archivis meta
backfill` once for the photos catalogued before.

**Coming from photodex** (the project's earlier name): your catalogue moves
from `~/.photodex` to `~/.archivis` by itself the first time `archivis`
runs, and `photodex.db` becomes `archivis.db`; nothing is re-indexed. The
old `PHOTODEX_DATA` and `PHOTODEX_AUTH` variables still work. Replace the
old services with the ones in this guide:

```sh
# Ubuntu
sudo systemctl disable --now photodex photodex-index.timer photodex-index 2>/dev/null
sudo rm -f /etc/systemd/system/photodex*.service /etc/systemd/system/photodex*.timer
[ -f /etc/photodex.env ] && sudo mv /etc/photodex.env /etc/archivis.env   # then rename PHOTODEX_AUTH inside it, or leave it: both work
sudo rm -f /usr/local/bin/photodex
# macOS
for j in serve index; do launchctl bootout gui/$(id -u)/com.photodex.$j 2>/dev/null; rm -f ~/Library/LaunchAgents/com.photodex.$j.plist; done
sudo rm -f /usr/local/bin/photodex
```

then follow the service steps above. On macOS, give `/usr/local/bin/archivis`
Full Disk Access (step 4).

## Comparing the Neural Engine, GPU and CPU

On a Mac, `--provider auto` is CoreML on every unit: the Neural Engine,
GPU and CPU. `--provider coreml-gpu` keeps it off the Neural Engine, and
`--provider cpu` uses ONNX Runtime alone. To see what each gives on your
Mac, run the model tests with each one, from a checkout of the source:

```sh
cd ~/src/archivis
export ARCHIVIS_TEST_MODELS=~/.archivis/models ONNXRUNTIME_LIB=~/.archivis/lib/libonnxruntime.dylib
for p in coreml-gpu coreml; do
  ARCHIVIS_TEST_PROVIDER=$p go test -count=1 -v -run 'ProviderMatchesCPU|Faces|CLIP' ./internal/ml/ 2>&1 |
    grep -E 'cos|faces|CLIP image .*,|PASS|FAIL|unavailable'
done
```

- **Quality.** Each provider's CLIP and face embeddings are compared with
  the CPU's on the same photos (`cos` 1.0000 is identical), and with the
  Python models' references. The Neural Engine computes in 16-bit floats,
  so a cos a little under 1 is expected there; above about 0.99, search
  results and face matches barely change. A `FAIL` against the references
  means a provider strays further from the Python models than the CPU's
  tolerances allow.
- **Speed.** The last lines time one CLIP image, one CLIP text and one
  group photo's faces on each. On an M2 Pro, for example: CLIP image 56 ms
  on the CPU and about 80 ms on CoreML, CLIP text 33 and 56 ms, and faces
  612 ms on the CPU but about 50 ms on CoreML (GPU or Neural Engine alike).
  These are single calls; indexing runs several photos at once, so judge
  a change by how many photos an index run does per second.
- **Each model on its own provider.** `--clip-provider` and
  `--face-provider` run CLIP (search, tags; MUSIQ goes with it) or the face models on another
  provider than `--provider` gives the rest, for instance CLIP on the CPU
  and faces on CoreML: `--clip-provider cpu`.
- **To switch the services,** set the flag right after `serve` and after
  `index` in their plists, replacing any there already (the last one given
  wins), and load them again (a restart with `kickstart` keeps the old
  arguments; the third line is for services that [start at
  boot](#start-at-boot-with-nobody-logged-in)):

  <!-- ci: switch-provider (run as written by the deploy job in .github/workflows/ci.yml) -->
  ```sh
  flag=provider; val=coreml-gpu   # or cpu; auto (the default) to go back
  # flag=clip-provider; val=cpu   # CLIP alone (or face-provider); val= (empty) to follow --provider again
  d=~/Library/LaunchAgents; dom=gui/$(id -u); s=        # agents
  # d=/Library/LaunchDaemons; dom=system; s=sudo        # services started at boot
  for j in serve index; do
    p=$d/com.archivis.$j.plist
    n=0   # drop the flag: -flag or --flag, with its value or =value
    while v=$($s /usr/libexec/PlistBuddy -c "Print :ProgramArguments:$n" "$p" 2>/dev/null); do
      case "$v" in
        -$flag|--$flag) $s /usr/libexec/PlistBuddy -c "Delete :ProgramArguments:$n" -c "Delete :ProgramArguments:$n" "$p" ;;
        -$flag=*|--$flag=*) $s /usr/libexec/PlistBuddy -c "Delete :ProgramArguments:$n" "$p" ;;
        *) n=$((n+1)) ;;
      esac
    done
    [ $j = serve ] && i=2 || i=4   # after "archivis serve", or "caffeinate -i archivis index"
    if [ -n "$val" ]; then
      $s /usr/libexec/PlistBuddy -c "Add :ProgramArguments:$i string --$flag" \
        -c "Add :ProgramArguments:$((i+1)) string $val" "$p"
    fi
    $s launchctl bootout $dom/com.archivis.$j
    while $s launchctl print $dom/com.archivis.$j >/dev/null 2>&1; do sleep 1; done   # until it has stopped
    $s launchctl bootstrap $dom "$p"
  done
  ```

  Embeddings already catalogued stay as they are; at a cos near 1 they mix
  fine with new ones.

`coreml` runs on the Neural Engine, so a Mac whose Neural Engine driver
panics may panic during this run too: save your work first.

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| The Mac restarts by itself, and `/Library/Logs/DiagnosticReports/*.panic` names `AppleH11ANEInterface` | A kernel panic in macOS's Neural Engine driver, which Archivis uses through CoreML. Install macOS updates first. If it happens again, keep Archivis off the Neural Engine with `--provider coreml-gpu` (or `--provider cpu`) on both services; see [Comparing the Neural Engine, GPU and CPU](#comparing-the-neural-engine-gpu-and-cpu). A panic naming other drivers points to hardware: run Apple Diagnostics (hold the power button at start-up, then ⌘D). Either way, send the `.panic` file to Apple with Feedback Assistant. |
| `onnxruntime shared library not found` | Run `archivis setup`. On Intel Macs install it with Homebrew (macOS step 3). A custom location can be given with `--ort-lib` or `ONNXRUNTIME_LIB`. |
| HEIC files listed by `archivis errors` with "Unsupported codec" | Ubuntu: `sudo apt install libheif-plugin-libde265`, then `archivis index --retry-errors <folders>`. |
| macOS: the index finds no files on `/Volumes/...`, or "operation not permitted" | Full Disk Access is missing (macOS step 4). |
| `warning: skipping /mnt/archive1: not a folder` | That drive isn't mounted; the rest were indexed. Check `lsblk` / `mount`. |
| The web interface is killed, or the machine swaps heavily | Not enough RAM for the catalogue (about 1.1 GB per million photos plus faces, plus 1.4 GB). Add memory, or run `serve` on a bigger machine pointed at the same data directory. |
| `address already in use` | Something else uses port 8088: change `--addr` (e.g. `127.0.0.1:8090`). |
| Names can't be saved through a proxy ("cross-origin request refused") | The proxy rewrites the `Host` header. Pass it through unchanged. |
| `another archivis index is already running on this catalogue` | Only one index runs at a time (for example, the nightly job while your first index is still going). Wait for it to finish, or stop it (`sudo systemctl stop archivis-index`, or Ctrl-C in its terminal); the next run resumes. |
| `list` or `export` says "raise --limit, or 0 for all" | Results are capped at `--limit` (default 100); pass a larger number, or `--limit 0` for all. |
| A run was interrupted | Run the same `index` command again; it resumes. `archivis errors` lists files that could not be read. |
