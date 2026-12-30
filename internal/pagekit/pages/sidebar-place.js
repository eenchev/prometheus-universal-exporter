// The sidebar stays scrolled as far as it was when a link leads to another
// page. It runs before the page is first drawn, so the sidebar never jumps.
// The place is kept for the tab, and for the server by the address of its
// first page, as two servers behind one host have sidebars of their own.
(() => {
  const sidebar = document.getElementById("sidebar");
  const key = "sidebarScroll:" + document.querySelector("header.top .brand").href.replace(/[?#].*/, "");
  try { sidebar.scrollTop = Number(sessionStorage.getItem(key)) || 0; } catch (error) { /* from the top, then */ }
  addEventListener("pagehide", () => {
    try { sessionStorage.setItem(key, sidebar.scrollTop); } catch (error) { /* not kept */ }
  });
})();
