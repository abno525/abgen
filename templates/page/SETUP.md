## How it's set up

Static files on Cloudflare: what is in `public/` is the site. No build step and no server code.

| File | What it is |
|---|---|
| `public/index.html`, `style.css`, `app.js` | The page. Colours are variables at the top of `style.css`. |
| `public/_headers` | What the page may load. If it needs data from another site, allow exactly that address in `connect-src`. |
| `public/404.html` | For addresses that don't exist. |
| `wrangler.jsonc` | The site's name and address: __DOMAIN__. |

`npm run dev` starts it. Logic that is worth testing goes in a file of its own that doesn't touch the page, with tests for `node --test` in `test/`.
