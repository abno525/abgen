import { Hono } from "hono";
import { secureHeaders } from "hono/secure-headers";
import { Page } from "./page";

const app = new Hono<{ Bindings: Env }>();

app.use(secureHeaders({
  contentSecurityPolicy: {
    defaultSrc: ["'none'"],
    scriptSrc: ["'self'"],
    styleSrc: ["'self'"],
    imgSrc: ["'self'", "data:"],
    connectSrc: ["'self'"],
    formAction: ["'self'"],
    baseUri: ["'none'"],
    frameAncestors: ["'none'"],
  },
}));

app.get("/", (c) => c.html(
  <Page title="__NAME__">
    <h1>__NAME__</h1>
    <p>This is where it starts.</p>
  </Page>,
));

app.notFound((c) => c.html(
  <Page title="Not found · __NAME__">
    <h1>Not found</h1>
    <p>There is nothing at this address. <a href="/">Go to the start</a></p>
  </Page>,
  404,
));

export default app;
