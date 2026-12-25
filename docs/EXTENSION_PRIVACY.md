# Privacy policy for the Hopper browser extension

*Last updated: 25 December 2026*

The Hopper extension sends download links from your browser to a Hopper
server that you run yourself. The developer runs no server for it and
receives no data. The extension contains no analytics, no advertising and
no third-party code.

## What is sent to your Hopper server

Data goes only to the address you enter in the extension's options.

| Data | When |
|---|---|
| The content of a Click'n'Load button: links, package name, passwords and the source the page states | when a page submits it to `127.0.0.1:9666` |
| The content and name of a downloaded `.dlc` file, and of a `.txt` file if you switch that on | when you start such a download and have entered an API token |
| Your API token | with file imports, with the connection check when you open the popup, and to renew the token before it expires |

To read a `.dlc` or `.txt` download, the extension requests that file once
more from the site you are downloading it from.

Click'n'Load data is sent over plain HTTP, and so is the API token when
your Hopper address starts with `http://`. That is meant for your own
network or a VPN.

## What is stored in your browser

- Your settings: the server address and the import switches. If you have
  browser sync turned on, your browser syncs them between your devices.
- Your API token, on this device only.
- The time, site, number of links and result of the last Click'n'Load
  import, and the names of up to five containers without links, until you
  open the popup. On this device only.

Removing the extension deletes this data. What your Hopper server stores
is under your control there.

## Why it needs access to all websites

Click'n'Load buttons can appear on any website, and your Hopper server can
have any address. The extension's script runs on every page, but it only
reacts to requests to `127.0.0.1:9666`. It does not collect page content or
your browsing history.

## Limited use

The use of information received by the extension adheres to the
[Chrome Web Store User Data Policy](https://developer.chrome.com/docs/webstore/program-policies/),
including the Limited Use requirements.

## Contact

Questions: [open an issue](https://github.com/simuuh/hopper-downloader/issues).
Changes to this policy are visible in this file's history.
