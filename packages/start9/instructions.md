# TimeStamp

Your personal and family timeline archive, kept in plain folders on your own StartOS server.

## Trust this server's certificate first

StartOS signs its own `https://` addresses. Each phone and computer has to trust this server's root
certificate once, or TimeStamp won't open cleanly at home or over StartTunnel. Steps for every device
are in [Start9's guide](https://docs.start9.com/start-os/trust-ca.html). In short:

1. On the device, open `http://your-server-name.local` (**http**, not https) and download the
   certificate. In StartOS it is also under **System → About this Server**.
2. **Android 13+:** Settings → Security → More security settings → Encryption & credentials → Install a
   certificate → **CA certificate** → Install anyway, and pick the file. Then use Chrome: Firefox needs
   the extra steps in the guide.
3. **iPhone:** download it in Safari, install the profile under Settings → General → VPN & Device
   Management, then turn it on under Settings → General → About → Certificate Trust Settings.

## New here

1. Before starting the service, run **Create First Account**. It shows your password once, so save it.
   Add your **npub** if you also want to sign in with a Nostr key, or add keys later in the app.
2. Start the service, open the **Web UI**, and sign in.
3. Built-in themes (`plain`, `wall`, `nightglass`, `festival`, `chamber`, `heirloom`) are ready right
   away. Extra downloadable themes (`chronicle`, `darkroom`) can be uploaded in **Themes**.

## Addresses

TimeStamp works at every address StartOS gives its Web UI: `.local` and the LAN IP at home, StartTunnel
or a domain away from home, and Tor (in Tor Browser). Use the `https://` addresses for normal browsing.
You sign in once at each. **Choose Link Address** picks which address goes into links such as
invitations and password resets.

## Settings

Run **Configure TimeStamp** to change your home time zone (default `America/New_York`), turn on
OpenTimestamps sealing, or point TimeStamp at your own OpenAI-compatible transcription (`TRANSCRIBE_URL`)
or embeddings (`EMBED_URL`) sidecar. Hostnames from those URLs are added to `OUTBOUND_ALLOWED_HOSTS`
automatically.

## Locked out

Stop the service and run **Reset an Account**. It signs that account out everywhere and shows a new
password once. Start the service and sign in with it.

## Backups

StartOS backups carry the entire `main` volume: `archives/` (the canonical plain-folder records and
media), `secrets/`, `themes/`, `timestamp.db`, and package settings. Before each backup, TimeStamp
writes a clean SQLite snapshot (plus companion themes zip when custom themes are installed); after a
restore, it restores that snapshot, reconciles from disk, and rotates `sync_epoch` so clients reload.
