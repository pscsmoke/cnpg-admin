# headlamp-cnpg-admin

A [Headlamp](https://headlamp.dev/) plugin that shows CloudNativePG clusters,
backups, scheduled backups and poolers, with links into the cnpg-admin web
dashboard for operations. Read-only.

Install, settings, permissions and development: [docs/admin/headlamp.md](../../docs/admin/headlamp.md).

```sh
npm ci
npm run lint && npm run tsc && npm test
npm run package
```
