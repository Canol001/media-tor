# MEDIA-TOR: getting started

Turn an old computer into your own private drive and phone backup.

**You need:** an old **64-bit** PC with Ubuntu or Debian (`uname -m` shows
`x86_64`), a home router, and the file `mediator-setup.run`
([Releases](../../releases), or from whoever gave you this guide). Phone backup
needs Android 10 or newer.

## 1. Install on the old PC

1. Connect it to the router, preferably by cable.
2. Put `mediator-setup.run` in its **Downloads** folder, for example with a USB drive.
3. Open **Terminal** and run these. Your password does not show as you type.
   ```bash
   cd ~/Downloads
   sudo sh mediator-setup.run
   ```
4. Answer **y** to opening the firewall to your home network (asked only if the
   firewall is on) and **y** to keeping the computer awake.
5. **Write down** the address and the **setup code** it prints.
6. Restart the PC. MEDIA-TOR starts by itself.

## 2. Create your account

1. On any device at home, open `https://mediator.local:8444`. If that does not
   open, use the numbered address, such as `https://192.168.1.20:8444`.
2. The browser warns about the certificate. This is expected, because your server
   made its own: choose **Advanced**, then continue.
3. Enter the setup code, a name, and a password of at least 8 characters.

## 3. Use your files

Open the same address on any computer and sign in. Upload by dragging files onto
the page; view pictures, play music and video, look inside ZIP files, and
download. Nothing needs to be
installed. **Overview** shows how the server is doing.

## 4. Back up a Windows computer

1. On that computer, open the server's page, go to **Backups** and download the
   **Windows app**. Run it. Windows warns about unsigned programs: choose
   **More info**, then **Run anyway**.
2. Agree to install. The settings page opens.
3. In the server's page press **Show pairing code** and copy the link for a
   Windows computer. Paste it into the settings page and press **Connect**.
4. Tick your folders and press **Start backing up**.

New and changed files are copied every 30 minutes to **Files → Computer
backup**. Nothing on your computer is changed or deleted.

## 5. Back up your phone

1. Connect the phone to the same Wi-Fi as the server.
2. On the computer open **Backups** and press **Show pairing code**.
3. Scan the square with the phone's camera, open the link and accept the warning.
4. Press **Download the app** and install it. Android may ask you to allow apps
   from your browser, or warn that the app is not from the Play Store.
5. Return to the page, press **Open the app and connect**, and confirm.
6. Allow the permissions, then tap **Allow background backup**.

Your photos, videos and music appear under **Files → Phone backup**. The app
only copies: it never deletes anything.

## 6. Get files back

Open **Files** in the Windows app, or **Browse and download files** on the
phone. Tick what you want and download it, or take the whole folder. Downloads go
to **Downloads → MEDIA-TOR**, and nothing is overwritten.

A device sees its own backup. To let it reach all your files, change **Can
download** for it on the server's **Backups** page.

## If something goes wrong

| Problem | Do this |
|---|---|
| Lost the setup code | On the server: `sudo cat /var/lib/mediator/setup-code` |
| Forgot your password | `sudo runuser -u mediator -- mediator user passwd -data /var/lib/mediator NAME` |
| The page does not open | Check both devices are on the same network, then `systemctl status mediator` |
| The phone cannot connect | Use the same Wi-Fi (not a guest network) and show a new code |
| The app will not download | Copy `mediator-backup.apk` to the phone by USB cable and install it |

## Look after it

- **Keep a second copy** of important files. An old disk can fail, and the server
  is not backed up automatically.
- **Reserve the server's address** in your router so that it does not change.
- **Do not open its ports to the internet** in your router.
- **To upgrade**, run the newer `mediator-setup.run` the same way.

## Not possible yet

Backups and browsing work **at home**. Reaching the server from elsewhere
needs a rented server and currently joins only Linux computers (see
[NETWORK.md](NETWORK.md)). Searching across several devices and managing disks
are not built yet.
