# Security Policy

## Supported versions

| Version | Supported |
| ------- | --------- |
| 2.6.x   | Yes |
| 2.5.x   | Yes |
| < 2.5   | Best-effort patches only |

## Reporting a vulnerability

Please report security issues privately — do not open a public GitHub issue for exploitable bugs.

- Email: open a private security advisory on the [go-kvolt/kvolt](https://github.com/go-kvolt/kvolt) repository (GitHub Security Advisories), or contact the maintainers listed in the repo.
- Include: affected version/tag, reproduction steps, and impact.

We aim to acknowledge reports within a few days and ship fixes in a patch release when confirmed.

## Hardening notes

- Prefer JWT `Claim`-based tenant resolution over trusting `X-Tenant-ID` alone.
- Use a strong `JWT` / CSRF `Secret` in production; rotate on compromise.
- Bound idempotency and rate-limit stores (`MaxKeys`); use Redis stores for multi-instance.
- `Context.Redirect` only follows same-origin paths. Pass user-supplied "next" URLs to it, never to `RedirectURL`.
- Set `session.Manager.MaxAge` for an absolute session lifetime. It is stored next to the session, so it holds across restarts and instances. Sessions created before `MaxAge` was set are rejected once it is on.
- Verify webhooks and provider callbacks with `middleware.VerifySignature` and a `TimestampHeader`, so a captured request cannot be replayed later. Keep the secret out of source control and rotate it with a second entry in `Secrets`.
- With `RequirePermissionFrom`, check that the resolved permission comes from a known list (for example known record types) and return 404 for anything else; never build a permission from free text without checking it.
- Keep dependencies updated (Dependabot / `govulncheck`).
