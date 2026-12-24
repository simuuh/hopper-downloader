# Live tests for debrid services

The normal tests run against simulated API responses. This one runs the
Real-Debrid, AllDebrid, Debrid-Link and Premiumize.me plugins against the
real service with your own account. CI never runs it.

For each service it checks the account, the host list, resolving a link,
fetching the direct link and downloading the first 64 KiB of the file.

## Running it

1. Create `.env.live` in the repository root (it is in `.gitignore`) with
   one line for each service you have an account with:

   ```sh
   HOPPER_LIVE_REALDEBRID_KEY=...
   HOPPER_LIVE_ALLDEBRID_KEY=...
   HOPPER_LIVE_DEBRIDLINK_KEY=...
   HOPPER_LIVE_PREMIUMIZE_KEY=...

   # A hoster link to a file you may download, supported by the services
   # above. Without one, only the account and the host list are checked.
   HOPPER_LIVE_LINK=https://...
   ```

   Services that don't support the same host can have their own link, for
   example `HOPPER_LIVE_PREMIUMIZE_LINK`. Environment variables with these
   names take precedence over the file.

2. Run the test:

   ```sh
   go test -tags live -count=1 -v ./plugins/livetest
   ```

Services without a key are reported as `SKIP`. The link is added to your
account's history at the service, and services with a quota may count the
whole file.

## Reporting the result

The output contains no key, link, file name or account details and can be
pasted into an issue. After a successful run, update the service's row in
[COMPATIBILITY.md](COMPATIBILITY.md) and the "API research status" table in
[ARCHITECTURE.md](ARCHITECTURE.md).
