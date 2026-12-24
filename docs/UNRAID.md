# Hopper on Unraid

[`unraid/hopper.xml`](../unraid/hopper.xml) is a template for Unraid's
Docker page. Hopper isn't listed in Community Apps yet, so add the
template by hand.

## Installing

1. Open the Unraid terminal and download the template:

   ```sh
   curl -fsSLo /boot/config/plugins/dockerMan/templates-user/my-hopper.xml \
     https://raw.githubusercontent.com/simuuh/hopper-downloader/main/unraid/hopper.xml
   ```

2. Docker → Add Container → choose "hopper" under "Template".
3. Set **Downloads** to your downloads folder, for example
   `/mnt/user/downloads`, and apply.
4. Click the container's icon → Logs. The first start prints the password
   for the user `admin`. The Web UI opens from the same menu.

To change the password, open the container's console, run
`hopperd -set-admin-password` and restart the container.

## Good to know

- **Click'n'Load:** the template opens port 9666 to your network, because
  the [browser extension](REMOTE_CLICKNLOAD.md) sends links there. The port
  has no login, but links that arrive there stay paused until you start
  them. Remove the entry if you don't use Click'n'Load.
- **Permissions:** files belong to `nobody:users` (99:100), Unraid's
  default. Files that don't come from a RAR or 7z archive are readable by
  their owner only: containers running as 99:100 can open them, other
  users may not.
- **Backup:** `appdata/hopper` holds the database and the key that decrypts
  your stored accounts.
- **Other settings:** add a variable with the name from
  [hopper.example.yaml](../hopper.example.yaml), for example
  `HOPPER_LOG_LEVEL`. Most settings are in the Web UI.

## Submitting to Community Apps

For maintainers: check `ca_profile.xml` (it describes you, not the app),
then submit this repository at <https://ca.unraid.net/submit>. Run
"Validate" and "Scan" there first. The template uses the image tag
`latest` and links to files on `main`, so submit after both are released.
