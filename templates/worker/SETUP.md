## How it's set up

A Cloudflare Worker with Hono and TypeScript. The server makes the pages. Files in `public/` are served as they are.

| File | What it is |
|---|---|
| `src/index.tsx` | The addresses and what they answer. |
| `src/page.tsx` | The frame around every page. |
| `public/` | Styles, the icon, and scripts for the browser. Colours are variables at the top of `style.css`. |
| `test/` | Tests. They run in the same runtime as the real thing. |
| `wrangler.jsonc` | Name, storage and address: __DOMAIN__. |

- `npm run dev` starts it, `npm test` runs the tests, and `npm run typecheck` checks the types. Run both before you commit.
- What the browser may load is set in `src/index.tsx`. If a page needs another server, allow exactly that address.
- **To keep data,** use a Durable Object with SQLite: it is free, needs no setup outside `wrangler.jsonc`, and works in the tests.
- Check everything that comes from outside before you use it. A form that changes something must refuse other sites.
