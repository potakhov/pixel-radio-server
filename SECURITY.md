# Security

Please report security problems privately, through GitHub's **Report a vulnerability** button on this repository's
Security tab, not in a public issue. You'll get an answer within a week.

Worth knowing when you run it:

- Put the server behind HTTPS before exposing it to the internet ([reverse proxy](docs/reverse-proxy.md)), and set
  `TRUSTED_PROXIES` to your proxy's address only.
- The analyzer's `/internal` API is refused from outside private networks and through Cloudflare, and needs the worker
  token; still, don't route `/internal/` through your proxy.
- Passwords are stored with argon2id; sessions are random tokens, stored hashed. Sign-ins are rate-limited per address
  and per account name.
