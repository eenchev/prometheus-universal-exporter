// The sidebar stays scrolled as far as it was when a link leads to another
// page. It runs before the page is first drawn, so the sidebar never jumps.
// The place is kept for the tab, and for the server by the address of its
// first page, as two servers behind one host have sidebars of their own.
(() => {
  const sidebar = document.getElementById("sidebar");
  const key = "sidebarScroll:" + document.querySelector("header.top .brand").href.replace(/[?#].*/, "");
  try { sidebar.scrollTop = Number(sessionStorage.getItem(key)) || 0; } catch (error) { /* from the top, then */ }
  // The pages are swapped in one step (style.css). What is no page, such as
  // the self-metrics, takes no part in that, and Chrome would report an error
  // of the script on the way there, so it is not asked for then. The server's
  // pages are what the bar and the sidebar link, but for the endpoints; of
  // another server beside it, as in the demo, only pages are opened.
  addEventListener("pageswap", (event) => {
    if (!event.viewTransition || !event.activation) return;
    const to = new URL(event.activation.entry.url), home = document.querySelector("header.top .brand");
    const pages = [home, ...document.querySelectorAll(".chips a, .sidebar [role=group]:not([data-group=Endpoint]) a")];
    const page = to.searchParams.get("format") !== "json" && pages.some((link) => link.origin === to.origin && link.pathname === to.pathname);
    if (page || !to.pathname.startsWith(home.pathname)) return;
    event.viewTransition.ready.catch(() => {});
    event.viewTransition.skipTransition();
  });
  addEventListener("pagehide", () => {
    try { sessionStorage.setItem(key, sidebar.scrollTop); } catch (error) { /* not kept */ }
  });
})();
