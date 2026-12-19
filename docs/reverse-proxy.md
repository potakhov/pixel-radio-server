# Behind a reverse proxy

The server speaks plain HTTP on port 8080. For HTTPS and a name (the iPhone and Android apps need HTTPS outside your
home network), put a reverse proxy in front of it, and tell the server where the proxy is:

```
TRUSTED_PROXIES=172.18.0.0/16
```

The server believes `X-Forwarded-For` and `X-Forwarded-Proto` only from those addresses (and from loopback). With it
set right:

- sign-in limits count each visitor's own address, not the proxy's (otherwise one person's typos lock out everyone);
- the session cookie is marked `Secure` when the visitor came over HTTPS;
- the analyzer's `/internal` API stays refused to anyone outside your network (it also needs the worker token).

Which address to trust: the one the server sees connections come from. A proxy in another container on the same
Docker network comes from that network's range (`docker network inspect <network>`, the `Subnet`); a proxy on another
machine comes from that machine's address. Several are fine: `TRUSTED_PROXIES=192.168.1.1, 172.18.0.0/16`. Don't list
addresses anyone on the internet can connect from.

Leave `/internal/` unexposed if your proxy lets you; the analyzer talks to the server directly.

## Caddy

```
radio.example.com {
	reverse_proxy pixel-radio:8080
}
```

Caddy gets the certificate and sets the forwarded headers itself.

## Traefik

Labels on the `server` service in `deploy/compose.yaml` (Traefik on the same Docker network, with an `https`
entry point and a certificate resolver named `le`):

```yaml
    labels:
      traefik.enable: "true"
      traefik.http.routers.radio.rule: Host(`radio.example.com`)
      traefik.http.routers.radio.entrypoints: https
      traefik.http.routers.radio.tls.certresolver: le
      traefik.http.services.radio.loadbalancer.server.port: "8080"
```

## nginx

```nginx
server {
    listen 443 ssl;
    server_name radio.example.com;
    # ssl_certificate ...; ssl_certificate_key ...;

    location /internal/ { return 404; }
    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_buffering off;   # audio streams straight through
    }
}
```

nginx on the same machine connects from loopback, which is always trusted.

## Cloudflare Tunnel

`cloudflared` connects out from your network, so nothing needs opening on your router. Point the tunnel's public
hostname at `http://pixel-radio:8080` (or `http://<host>:8080`) and trust the address `cloudflared` connects from,
as above. Requests that come through Cloudflare are never let into the `/internal` API.
