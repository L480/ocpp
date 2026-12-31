# Security

## Reporting a vulnerability

Please report it privately through GitHub: *Security → Report a vulnerability* on this repository. Do not open a public issue for it.

## What this project does and does not protect

The UI and API have **no login of their own**. Run them behind a reverse proxy or access gateway that authenticates people (for example Cloudflare Access, oauth2-proxy, Authelia),
or publish the port only on `127.0.0.1` / your LAN. The first request that gets through is trusted completely.
`docker-compose.yml` publishes it on every address of the host, which is meant for a machine in a home network. On a host with a public address change it to `127.0.0.1:8080:8080` first; published Docker ports bypass ufw.

* **Whoever reaches the UI can send email through your SMTP account**, to any address, with text they choose (*Send test email*, email templates, notification channels).
* **Webhook channels can call any `http`/`https` address the container can reach, including your LAN.** That is deliberate (Home Assistant, ntfy and friends live there), so only give the UI to people you would also give that to.
  Redirects are not followed, the response is never stored or shown, and the URL is not logged.
* Webhook header values and signing secrets are stored in the SQLite database in clear text (they are needed to send). They are never returned by the API or written to logs, but anyone who can read `/data` can read them. SMTP credentials come from the environment and are never stored.
* A **start hook** has its own token (stored only as a hash) and can only start one card on one connector; failed tokens are limited per hook. A reverse proxy may expose just `/hooks/` to the system that calls it. Whoever holds the token starts a charge on that card.
* A **charging link** (`/charge/#<token>`) is made for the internet and needs no login. Its token (256 random bits, stored only as a hash) can read the state of one charger, the name of one digital card and of its person, and the energy and cost of the charge of that card until the car is unplugged, and start and stop charges with it. For such a charge it can also choose a current up to the maximum of the card, skip the card's charging schedule unless that is turned off for the card, and set the energy after which it stops. It can do nothing else, and it can never raise a maximum:
  the only input is a small, strictly parsed JSON body (up to 1 KiB), sessions of other cards only show as *in use*, and commands to the charger are limited (one per 3 s, no new start within 30 s). The token is in the fragment of the address, which browsers never send,
  so it is in no access log, referrer or link preview; pages and answers say `noindex`. Whoever holds the link can use it: replace or remove it under *People & cards*. It ends by itself when the card changes hands or is archived.
  A reverse proxy may expose just `/charge/`; no route of the UI or API can be reached through it.
* **One request a day goes to `api.github.com`** to look for a newer release (shown next to the version). It carries no data about your installation, not even the version. Set `UPDATE_CHECK: "false"` to turn it off; development builds never ask.
* The **charger port** (`:8887`) speaks WebSocket only, with optional HTTP Basic (OCPP security profile 1) and no TLS. Keep it on your LAN, never forward it to the internet. Cards are only identified by number, which is not a secret.

## Built-in hardening

* Cross-origin requests that change state are rejected; request bodies are limited to 1 MiB; JSON is parsed strictly; `ALLOWED_HOSTS` restricts the `Host` header (IP addresses and `localhost` are always accepted).
* The page is served with a strict Content-Security-Policy (no inline script or style). Email previews are shown in a sandboxed frame with their own policy.
* Templates are rendered in a sandbox with HTML escaping, a step limit, no includes and no file or network access. Header injection through names or subjects is stripped.
* The container runs as a non-root user on an empty (`scratch`) image with a read-only root file system and no capabilities (see `docker-compose.yml`).
* SQLite is the only state: `/data/plugkeeper.db`. Back it up with `sqlite3 plugkeeper.db ".backup out.db"` on the volume, or stop the container and copy the `plugkeeper.db*` files (the database uses WAL).
