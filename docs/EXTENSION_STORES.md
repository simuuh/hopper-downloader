# Publishing the browser extension

For maintainers. The extension has its own version in
`extension/manifest.json`; raise it with every change you publish, because
the stores accept each version only once.

The package for all three stores is `hopper-extension.zip` from the
[latest release](https://github.com/simuuh/hopper-downloader/releases).

## Before the first submission

- Release a Hopper version that contains the extension version you want to
  publish.
- Take at least one screenshot of 1280×800 pixels, for example the popup
  after an import next to the Web UI. Use a test file, not a real release
  name.

## Listing

**Name:** Hopper

**Summary** (up to 132 characters):

> Send Click'n'Load links and .dlc files from your browser to your own Hopper server, for example on a NAS.

**Description:**

> Hopper is a download manager that runs on your own NAS or server. This
> extension connects your browser to it.
>
> - Click'n'Load: links from a Click'n'Load button go to your Hopper server
>   instead of a program on your PC.
> - .dlc files: a downloaded container is imported and the download
>   cancelled. This needs an API token from your server.
> - The popup shows whether your server is reachable and what became of the
>   last import.
>
> You need a running Hopper server:
> https://github.com/simuuh/hopper-downloader
>
> Links go only to the server address you enter. No analytics, no
> advertising.

**Category:** Firefox "Download Management", Chrome "Tools", Edge
"Productivity".

**Privacy policy:**
`https://github.com/simuuh/hopper-downloader/blob/main/docs/EXTENSION_PRIVACY.md`

**Notes for reviewers:** the code is not minified or bundled and contains
no third-party libraries. To test it without a NAS, start the server with
Docker as described in the README; `http://localhost:9667` is the
extension's default address.

## Permission justifications (Chrome, Edge)

| Field | Text |
|---|---|
| Single purpose | Hands download links and link containers from the browser to the user's own Hopper server. |
| `declarativeNetRequest` | Redirects Click'n'Load requests to `127.0.0.1:9666` to the user's server where the page script could not catch them. |
| `storage` | Stores the server address, the import switches, the API token and the result of the last import. |
| `alarms` | Checks every 30 minutes whether the API token needs to be renewed on the user's server. |
| `downloads` | Detects `.dlc` downloads (and `.txt` downloads if switched on) and cancels them once the server has imported them. |
| Host permissions | Click'n'Load buttons can appear on any website, and the user's server can have any address. The page script only reacts to requests to `127.0.0.1:9666`. |
| Remote code | No. |

**Data usage:** tick "Website content" (links and containers) and
"Authentication information" (the token for the user's own server), and
confirm the three statements about selling, unrelated use and
creditworthiness. The manifest declares the same two types for Firefox.

## Firefox

Being listed on addons.mozilla.org also gives the extension the signature
that Firefox requires, and automatic updates.

1. Create an account at <https://addons.mozilla.org/developers/>.
2. Submit the zip as a new add-on, distributed "On this site". The ID
   `hopper@simuuh.ovh` in the manifest belongs to this account from then
   on.
3. For later versions, create a key under "Manage API Keys" and store it
   as the repository secrets `AMO_API_KEY` and `AMO_API_SECRET`. The
   workflow "Publish extension (Firefox)" then submits the version on the
   branch you start it from.

## Chrome

1. Register at <https://chrome.google.com/webstore/devconsole> (one-time
   fee) and verify your contact address.
2. Upload the zip and fill in the texts above.

Access to all websites makes a manual, longer review likely.

## Edge

1. Register at <https://partner.microsoft.com/dashboard/microsoftedge/>.
2. Upload the same zip with the same texts.

## After approval

Replace the manual steps in
[REMOTE_CLICKNLOAD.md](REMOTE_CLICKNLOAD.md#2a-browser-extension) with the
store links, and add them to the README and the landing page.
