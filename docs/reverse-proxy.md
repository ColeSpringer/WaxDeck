# Reverse proxy guide

WaxDeck serves everything on one origin: the web app, the REST API,
the WebSocket event channel, media streaming, share pages, and the
compatibility APIs all listen on port 4420. Put a TLS-terminating
reverse proxy in front before exposing it beyond your LAN, and proxy
the whole origin to it; do not split paths between servers.

Under compose the server shares the host's network, so a proxy on the
same host reaches it at `127.0.0.1:4420`, as the examples below do, and
`WAXDECK_TRUSTED_PROXIES` names `127.0.0.1`; a proxy running in Docker
reaches it at `host.docker.internal:4420` with
`extra_hosts: ["host.docker.internal:host-gateway"]`, and the trusted
address is that proxy's Docker subnet.

Four things trip generic proxy configs:

1. **WebSockets.** `/api/v1/ws` carries live sync and the remote
   control bus. The proxy must forward Upgrade requests.
2. **Streaming and long responses.** Audio streams, radio proxying,
   and job event streams are long-lived and unbuffered. Disable
   response buffering and give them generous or unlimited read
   timeouts. A paused player stops reading, and WaxDeck decides when
   to let it go: never for a signed-in listener, after 15 minutes at
   most for a visitor to a share link. A proxy that gives up on a
   stalled client sooner (nginx's `send_timeout`, a minute by default)
   cuts those streams first, so raise that limit for `/media/` and
   `/s/` and leave it alone elsewhere, where it is what clears a
   client that asks for a download and never reads.
3. **Upload sizes.** Chunked uploads and backup imports post large
   bodies; raise the body-size limit. An import is a whole archive in
   one request, up to 16 GiB: one over your limit is copied into the
   backup folder instead.
4. **App locations are paths.** `/music/albums/al-...` is a screen,
   not a file. WaxDeck answers those itself; a proxy that tries to
   serve or validate them breaks every deep link. See below.

After the proxy is up, set these on the server:

```sh
WAXDECK_PUBLIC_BASE=https://wax.example.com   # OIDC callbacks, share page previews, invite links
WAXDECK_COOKIE_SECURE=true                    # cookies are HTTPS-only
WAXDECK_TRUSTED_PROXIES=10.0.0.0/8            # whose X-Forwarded-For to believe
```

`WAXDECK_TRUSTED_PROXIES` is the one that is easy to skip and worth
not skipping. The login limiter counts attempts per caller address,
and behind a proxy every caller arrives from the proxy's - so five
failed logins from one person lock the whole household out for 30
seconds, then a minute, then two, then four, until the window lapses.
It is self-healing in the ordinary case (one correct password clears
the key for everybody) and not self-healing against somebody hammering
on purpose. Requests to join count the same way, one that is made as
well as one that is refused, since filling the queue is what that budget
is there to stop: on a shared address it caps how many people can ask in
a window. Joining by an invite is never held to it. Correct client
addresses make both budgets per person, which is what they were always
meant to be.

Set it to the CIDRs or addresses your proxies actually come from
(comma-separated; a bare address is taken as itself). The server then
walks `X-Forwarded-For` right to left and stops at the first hop that
is not on the list, which is the caller. **It begins only when the
socket address is itself on the list** - that is what makes it safe. A
request that did not arrive through a configured proxy gets no say in
its own address, so nobody can mint a fresh rate-limit budget by
sending a header. An unset or empty value keeps today's behaviour
exactly: the socket address, no header believed. A value that does not
parse refuses to start, rather than quietly trusting nothing.

A wrong password, at the sign-in form, while joining or when changing it,
is logged as `msg="auth failure" user=NAME ip=ADDRESS`, for fail2ban and
the like. The address is the caller's, worked out as above.

Do not add CORS headers at the proxy. The API is same-origin by
default, and a permissive CORS layer breaks the CSRF model.

Where a browser client on another origin has to reach the server - a
self-hosted Subsonic web app, say - name its origin in
`WAXDECK_CORS_ORIGINS` (comma-separated, exactly as the browser sends
it: scheme, host, and port, lowercase, no path) and let the server
answer. It matches exactly, never allows credentials, and anything that
is not a well-formed origin refuses to start rather than matching
nothing quietly. Empty, the default, leaves the server same-origin but
for `/media/hls/`: a Chromecast reads those streams from an origin of
its own, so they answer any, and the token in each URL says who may
read it.

The web app is a cross-origin-isolated WebAssembly build and the
server already sends the required COOP and COEP headers; pass response
headers through untouched.

Cover art URLs carry a version in `?v=`. The server answers
`private, max-age=31536000, immutable` when it names the cover served
and `private, no-cache` when it does not, varying by credential, so
leave `Cache-Control` and `Vary` as sent: a proxy cache that keeps a
cover longer, or hands it to another user, shows a replaced cover late
or one the reader may not see.

## Deep links and the single-page fallback

Every screen has a real URL - `https://wax.example.com/music/albums/al-01J...`
- and none of those paths is a file on disk. WaxDeck does the
single-page fallback itself: a request for an unknown path that is a
document navigation gets `index.html`, and the app routes from there.
Anything that is not a navigation (a font, the wasm bundle, an icon)
still gets a 404, deliberately: handing HTML to a font loader fails
later and stranger, and the engine's own fallback machinery is pointed
at an unrouted path expecting exactly that 404.

The configurations below need nothing added for this - they proxy the
whole origin, and the fallback happens behind them. What breaks it is
adding a fallback of your own:

- **nginx**: no `try_files` and no `root` on the WaxDeck location. A
  `try_files $uri $uri/ =404` in front of `proxy_pass` answers 404 for
  every deep link, because nothing under those paths exists on the
  proxy's filesystem.
- **Caddy**: no `file_server`, no `try_files`, and no `root` directive.
  `reverse_proxy` alone is the whole configuration.
- **Traefik**: no `errors` middleware remapping 404 to a page of its
  own, and no static `file` provider serving the same host. A 404 from
  WaxDeck is a real 404 (a missing asset) and should reach the browser
  as one.

Two other rules of the same kind. Do not normalize or rewrite paths:
pids are case-sensitive ULIDs, and a lowercasing proxy does not produce
a 404 you can grep for - the lowercased path is still a navigation, so
the fallback answers 200 with the shell and the app reports that the
item does not exist. "Every link says the album is gone" is what path
normalization looks like from the outside. And do not strip query
strings - `/search?q=...` is a shareable result set.

To check a deployment, ask for a location the app owns and nothing on
disk answers. It should return the shell, not a 404:

```sh
curl -s -o /dev/null -w '%{http_code} %{content_type}\n' \
  -H 'Sec-Fetch-Mode: navigate' https://wax.example.com/settings/playback
# 200 text/html; charset=utf-8
```

A 404 here means something in front of WaxDeck is trying to serve the
path itself.

## Caddy

```caddyfile
wax.example.com {
    reverse_proxy 127.0.0.1:4420 {
        flush_interval -1
    }
    request_body {
        max_size 4GB
    }
}
```

Caddy forwards WebSockets automatically.

## nginx

```nginx
server {
    listen 443 ssl http2;
    server_name wax.example.com;

    # certificates ...

    client_max_body_size 4g;

    # Signed-in listening: WaxDeck never cuts a paused player, so the
    # proxy waits a day on one that has stopped reading.
    location /media/ {
        proxy_pass http://127.0.0.1:4420;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        proxy_buffering off;
        proxy_read_timeout 1d;
        proxy_send_timeout 1d;
        send_timeout 1d;
    }

    # Share links: WaxDeck lets a paused visitor go after 15 minutes at
    # most, so twenty leaves the proxy a margin.
    location /s/ {
        proxy_pass http://127.0.0.1:4420;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        proxy_buffering off;
        proxy_read_timeout 1d;
        proxy_send_timeout 1d;
        send_timeout 20m;
    }

    # Everything else keeps nginx's own minute for a client that has
    # stopped reading. Uploads go through here too, unbuffered, because
    # WaxDeck judges a sender by the bytes it sees arrive.
    location / {
        proxy_pass http://127.0.0.1:4420;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        proxy_buffering off;
        proxy_request_buffering off;
        proxy_read_timeout 1d;
        proxy_send_timeout 1d;
    }
}

# in the http block:
map $http_upgrade $connection_upgrade {
    default upgrade;
    ""      close;
}
```

## Traefik

```yaml
http:
  routers:
    waxdeck:
      rule: "Host(`wax.example.com`)"
      service: waxdeck
      tls: {}
  services:
    waxdeck:
      loadBalancer:
        servers:
          - url: "http://127.0.0.1:4420"
        responseForwarding:
          flushInterval: "-1"
```

Traefik forwards WebSockets automatically and has no default body
limit.

## Subpath hosting

Hosting under a subpath (`https://example.com/wax/`) is not
supported. The web app, media URLs, and share links are all rooted at
the origin. Use a dedicated hostname.

## Cast devices and the proxy

LAN cast devices (Chromecast, DLNA) fetch media over plain LAN HTTP
directly from the server, never through your public proxy. That path
is governed by `WAXDECK_ADVERTISE_BASE` and works even when the proxy
is internet-facing; see the connect and casting page.
