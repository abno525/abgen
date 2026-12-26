// abgen adds this to a page while it is shown beside a conversation. It tells the
// panel where the page is, and goes back, on or to another page when asked to.
(() => {
  if (parent === self || parent !== top) return; // a frame in the page
  const panel = location.origin.replace(/\/\/p\d+(-\d+)?\./, "//"), all = self.navigation;
  const path = (at) => at.pathname + at.search + at.hash;
  const titled = () => (document.title || document.readyState !== "loading" ? document.title : undefined); // it may still come
  const say = () => parent.postMessage({ abgen: "at", path: path(location), title: titled(), back: !!all?.canGoBack, on: !!all?.canGoForward }, panel);
  all?.addEventListener("currententrychange", say);
  // Not every page can speak: a PDF can't, for one. So this one says where it leads.
  all?.addEventListener("navigate", (ev) => {
    const to = new URL(ev.destination.url);
    if (!ev.destination.sameDocument && ev.downloadRequest === null && to.origin === location.origin) parent.postMessage({ abgen: "to", path: path(to) }, panel);
  });
  for (const e of ["pageshow", "hashchange", "popstate"]) addEventListener(e, say);
  addEventListener("DOMContentLoaded", () => { // its title is there now, and may change
    say();
    if (document.head) new MutationObserver(say).observe(document.head, { childList: true, characterData: true, subtree: true });
  });
  addEventListener("message", (ev) => {
    if (ev.origin !== panel || ev.source !== parent) return;
    const { abgen, path: to } = ev.data ?? {};
    if (abgen === "back") all?.back();
    if (abgen === "on") all?.forward();
    if (abgen === "reload") location.reload();
    if (abgen === "go") location.assign(new URL(to, location.origin));
  });
  // What would open in a new tab of the browser gets one in the panel, if it is the
  // project's own. Only the panel can reach the project's other servers.
  const click = (ev) => {
    const a = ev.composedPath().find((x) => x.matches?.("a[href]")), to = a && URL.parse(a.href?.baseVal ?? a.href, document.baseURI);
    if (!to || ev.defaultPrevented || ev.button > 1 || ev.shiftKey || a.hasAttribute("download") || !/^https?:$/.test(to.protocol)) return;
    const local = /^(localhost|127\.0\.0\.1|0\.0\.0\.0|\[::1?\])$/.test(to.hostname);
    const beside = ev.button === 1 || ev.ctrlKey || ev.metaKey || /^_blank$/i.test(a.target);
    if (!local && !(beside && to.origin === location.origin)) return;
    ev.preventDefault();
    parent.postMessage({ abgen: "open", url: to.href, beside }, panel);
  };
  for (const e of ["click", "auxclick"]) addEventListener(e, click);
  say();
})();
