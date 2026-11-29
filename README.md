# MEDIA-TOR

**New here? Follow the [one-page guide](GUIDE.md).**

Your devices and files in one place, as a single program:

| Part | Runs on | Job |
|---|---|---|
| `files` | A device you open in the browser | Web app: console and file drive |
| `network` | Every device | Encrypted private network between your devices |
| `hub` | A server every device can reach | Sign-in of devices, relay, hub dashboard |

The network is described in [NETWORK.md](NETWORK.md). The server and network
run on Linux only for now; Windows computers and Android phones can back up.

## Set up a home server

You need an Ubuntu or Debian computer (64-bit PC) on your home network.

1. Copy `dist/mediator-setup.run` to it, for example with a flash drive, or
   from Windows: `scp dist/mediator-setup.run you@SERVER:`
2. On the server run `sudo sh mediator-setup.run` and answer its questions:
   whether to open the firewall to your home network, and whether the computer
   should stay awake. It ends by printing the server's address and a **setup
   code**.
3. On any device at home open `https://mediator.local:8444`, or the numbered
   address it printed. The browser warns once, because the certificate is the
   server's own. Enter the setup code and choose your name and password.
4. Open **Backups**, press **Show pairing code** and scan the square with the
   phone's camera.

If `mediator.local` does not open on a device, use the numbered address. To give
the server another name, add `MEDIATOR_ARGS=-name othername` to
`/etc/default/mediator` and restart it.

## Upgrade, and the network parts

Run the new `mediator-setup.run` the same way: with nothing after it, it upgrades
the parts already installed. To add the private network, name the parts:

```bash
sudo sh mediator-setup.run network files    # a home server on your network
sudo sh mediator-setup.run hub network      # the VPS
```

Nothing is reachable from outside your home until you join a network
([NETWORK.md](NETWORK.md)). The installer backs up to `/root/mediator-backup`,
keeps accounts, files and network identities, replaces the earlier `mtnet`
services, and restores the old setup if a new service does not start.

By hand, if you skipped the firewall question:

```bash
sudo ufw allow from 192.168.1.0/24 to any port 8080,8444 proto tcp
sudo ufw allow in on mtnet0 to any port 8080,8444 proto tcp
```

An account can also be made without the browser:
`sudo runuser -u mediator -- mediator user add -data /var/lib/mediator yourname`

## The console

| App | What it shows |
|---|---|
| **Overview** | Every device with processor, memory and disk use, and recent activity |
| **Devices** | One device in detail: graphs of the last hour or day, services, processes, disks; network connection and management |
| **Files** | The file drive |
| **Activity** | Sign-ins, file changes and network changes made through this web app |

Monitoring only reads: nothing here can restart, shut down or open a terminal on
a device. Only the owner sees how this computer is doing. Other devices are
shown on a device allowed to manage the network: each sends its measurements to
the hub every 15 seconds (a few megabytes a day). To stop a device sending them,
add `-monitor=false` to `MEDIATOR_AGENT_ARGS`. Graph history is kept in
memory and starts again after a restart. Command lines of programs are never
collected.

## Phone backup (Android)

The app backs up new photos, videos and audio to `Files / Phone backup / <phone>`,
keeping their dates. It never deletes anything, on either side. It needs Android
10 or newer.

1. Connect the phone to the same Wi-Fi as the server.
2. In the web app open **Backups** and press **Show pairing code**.
3. Scan the square with the phone's camera and open the link. Accept the
   certificate warning.
4. Press **Download the app** and install it (Android asks you to allow this).
5. Return to the page, press **Open the app and connect**, and confirm.

Without a camera, install the app from the same page and type the address and
code into it.

A paired phone can add files to its own backup folder and download them back
(see **Downloading to a device** for more). It can never change or delete
anything on the server. Remove a lost phone on the **Backups** page. The app
learns the server's addresses and name, and tries each, so a changed number is
usually found by the name. Reserving the number in your router is still the
surest way.

Build the app with `powershell -File android\build.ps1` (Java 17 and the Android
SDK). It is signed with a key in `%USERPROFILE%\.mediator`: back that folder up,
because updates need the same key. Rebuild the server afterwards, which carries
the app inside it.

## Downloading to a device

Both apps can browse, search and download:

- **Phone:** tap **Browse and download files**. Files are saved in
  `Downloads / MEDIA-TOR`, keeping their folders, and are not backed up again.
- **Windows:** open the **Files** tab. Files are saved in
  `Downloads\MEDIA-TOR`, or a folder you choose, which backups pass over.

**Download this folder** (or **Download all here**) at the top restores a
device's whole backup. Nothing on the device is overwritten: a different file of
the same name is saved beside it, and one already there is not fetched again.

At first a device sees **only its own backup**. On the web app's **Backups**
page, set **Can download** to **All files** to let it reach everything, for
example to restore an old phone's backup onto a new one. Whoever holds such a
device can read all your files, so remove it if it is lost. Allowing this needs
the private `https://` address. Connecting a device again keeps the setting only
if it was still connected; otherwise allow it again.

Downloading works where backup does: on your home network.

## Connecting a device again

A device that connects again, for example after **Disconnect** or after the app
was reinstalled, continues in its earlier folder, so nothing is sent twice. This
needs the current apps. A device removed on the **Backups** page and added
under the same name also takes up its folder again.

## Windows backup

MEDIA-TOR Backup copies chosen folders of a Windows 10 or 11 computer to
`Files / Computer backup / <computer>`. It needs no administrator rights.

1. In the web app open **Backups**, choose **Windows app** to download it, and
   run it. Windows warns because the program is not signed: choose **More info**,
   then **Run anyway**.
2. Agree to install. An icon appears near the clock and the settings page opens.
3. On the web app press **Show pairing code**, copy the link for a Windows
   computer, paste it into the settings page and press **Connect**.
4. Choose the folders and press **Start backing up**.

It looks for new and changed files every 30 minutes, and on **Back up now**. It
only copies: nothing on the computer is changed, and deleting a file keeps the
server's copy. A changed file takes its name on the server, and the earlier
version stays in the Trash for 30 days. It leaves out temporary files,
`node_modules` folders, files kept only online by cloud services, and links to
other places. A file another program has locked is tried again later. Remove it
from Windows' list of apps; backed-up files stay on the server.

## Changing the network

Under **Devices**, **My network**, **Connect & manage**, you can change the
network only as the owner, and only when the page is opened **on that
computer** (`http://localhost:8080`) or **over the private network**
(`http://10.77.x.x:8080`). Plain home Wi-Fi is not encrypted, so over it the
page is read-only. With several accounts, name the owner in
`/etc/default/mediator`: `MEDIATOR_ARGS=-owner yourname`.

To add, approve and remove devices from there, open the hub dashboard and
choose **Allow managing** for the device.

## The file drive

What it does:

- User accounts, each with a private set of files
- A web interface in the style of Google Drive for computers and phones, with
  light and dark themes
- A tree of folders and files, list and grid layouts, picture thumbnails and a
  details panel
- Upload files or whole folders, by button or drag and drop; large uploads
  resume after interruptions and never overwrite
- Preview pictures, video, audio, PDF and text
- Select several items; move them by dragging or from a menu; rename and copy;
  download folders and selections as ZIP
- Open a ZIP file to see inside, view or download single files, and extract a
  file, a folder or everything. Extracting never overwrites, and is refused if
  the disk would fill. Password-protected files cannot be extracted; other
  archive types (RAR, 7z) cannot be opened
- Search by name, recent files, starred items, filters and sorting
- Trash, emptied automatically after 30 days
- Space used and free disk space

## Using it

| To | Do this |
|---|---|
| Open an item | Double-click it (tap on a phone) |
| Select several | Ctrl or Shift click, or drag a box (long-press on a phone) |
| See all actions | Right-click, or the ⋮ button |
| Move | Drag onto a folder, the tree or the path at the top |
| Keyboard | Arrows, Enter, F2 rename, Delete, Ctrl+A, `/` to search |

Thumbnails are made for JPEG, PNG and GIF pictures, not for HEIC, WebP or
video. Which videos play depends on the browser; MP4 (H.264) is the safest.

## Managing users

Run these on the files server. No restart is needed.

```
sudo runuser -u mediator -- mediator user list   -data /var/lib/mediator
sudo runuser -u mediator -- mediator user passwd -data /var/lib/mediator NAME
sudo runuser -u mediator -- mediator user remove -data /var/lib/mediator NAME    # keeps the files
```

## Security

- **Do not forward port 8080 to the internet.** Reach the drive from outside
  through the private network.
- Plain HTTP is not encrypted: others on your network could read passwords and
  files. Use only a network you trust, or give `serve` a certificate with
  `-tls-cert` and `-tls-key`.
- Passwords are stored as salted PBKDF2-SHA256 hashes. Five wrong attempts from
  one address block it for a minute.
- Restarting the server signs everyone out.
- Files on disk are not encrypted.

## Backups

Everything is in the data folder (`/var/lib/mediator`). Copy it to a second disk
regularly. There are no automatic backups yet.

## Not in this version

Sharing folders between devices, search across devices, Windows and Android on
the private network, share links, and automatic backups of the server itself.

## Development

Needs Go 1.25 or newer.

```
go test ./...
```

Build everything into `dist/`, including the one-file installer, from Git Bash
or Linux with `sh deploy/build.sh`. Or only the Linux server, from PowerShell
(use `386` for a 32-bit PC):

```powershell
$env:GOOS="linux"; $env:GOARCH="amd64"; $env:CGO_ENABLED="0"
go build -trimpath -ldflags="-s -w" -o dist/mediator-linux-amd64 .
Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED
```

A server built this way offers the Windows app only if
`web/mediator-backup.exe` was built first, as `deploy/build.sh` does.

| Folder | Contents |
|---|---|
| `main.go`, `network.go` | Commands and startup |
| `internal/auth` | Accounts and sessions |
| `internal/drive` | Files, folders, uploads, trash, stars and thumbnails |
| `internal/server` | Web API and its tests |
| `internal/mesh` | Network: hub, agent and relay |
| `internal/monitor` | Reading a computer's health |
| `internal/activity` | The record of what was done |
| `web` | Web interface, built into the program |
| `deploy` | Installer and Linux service files |
| `android` | The phone backup app |
| `internal/phones` | Paired phones and computers |
| `internal/backup`, `internal/backupapp` | The computer app: backup, downloads and its page |
| `cmd/mediator-backup` | The Windows backup program |
| `internal/qr` | The square code for pairing |
| `internal/mdns` | The server's name on the home network |
