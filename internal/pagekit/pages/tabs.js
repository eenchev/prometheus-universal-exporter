// The panels of a card as tabs: a hidden element with data-tabs, role=tablist
// and an id holds a button for each, role=tab, with the panel's id in
// aria-controls; the one that is aria-selected starts. Without JavaScript the
// tabs stay hidden and the panels show one under the other, each under its
// own title, which the tabs replace (.tabbed .tab-panel > .panel-title). The
// tab chosen is kept over a refresh, which swaps the card. A link to
// something in a panel, or to the panel itself, opens its tab. The arrows,
// Home and End move among the tabs.
(() => {
  "use strict";
  const main = document.querySelector("main");
  if (!main) return;
  const chosen = new Map();
  const tabsOf = (list) => [...list.querySelectorAll("[role=tab]")];
  const panelOf = (tab) => document.getElementById(tab.getAttribute("aria-controls"));
  function arrange(list) {
    const tabs = tabsOf(list), kept = tabs.find((tab) => tab.getAttribute("aria-controls") === chosen.get(list.id));
    const current = kept || tabs.find((tab) => tab.getAttribute("aria-selected") === "true") || tabs[0];
    for (const tab of tabs) {
      const on = tab === current, panel = panelOf(tab);
      tab.setAttribute("aria-selected", String(on));
      tab.tabIndex = on ? 0 : -1;
      if (panel && panel.hidden === on) panel.hidden = !on;
    }
    if (list.hidden) list.hidden = false;
    const card = list.closest("section");
    if (card) card.classList.add("tabbed");
  }
  function choose(tab) {
    const list = tab.closest("[data-tabs]");
    chosen.set(list.id, tab.getAttribute("aria-controls"));
    arrange(list);
  }
  const arrangeAll = () => { for (const list of main.querySelectorAll("[data-tabs]")) arrange(list); };
  // open shows the panel that holds the element a link names.
  function open(hash) {
    let id = hash.slice(1);
    try { id = decodeURIComponent(id); } catch { return; }
    const linked = id && document.getElementById(id), panel = linked && linked.closest("[role=tabpanel]");
    const tab = panel && [...main.querySelectorAll("[data-tabs] [role=tab]")].find((t) => t.getAttribute("aria-controls") === panel.id);
    if (!tab || tab.getAttribute("aria-selected") === "true") return;
    choose(tab);
    linked.scrollIntoView();
  }
  main.addEventListener("click", (event) => {
    const tab = event.target.closest("[data-tabs] [role=tab]");
    if (tab) choose(tab);
    // A link to the hash that the address has already changes nothing in it.
    const link = event.target.closest('a[href^="#"]');
    if (link) open(link.getAttribute("href"));
  });
  main.addEventListener("keydown", (event) => {
    const tab = event.target.closest("[data-tabs] [role=tab]");
    if (!tab) return;
    const tabs = tabsOf(tab.closest("[data-tabs]")), at = tabs.indexOf(tab);
    const to = { ArrowRight: (at + 1) % tabs.length, ArrowLeft: (at + tabs.length - 1) % tabs.length, Home: 0, End: tabs.length - 1 }[event.key];
    if (to === undefined) return;
    event.preventDefault();
    choose(tabs[to]);
    tabs[to].focus();
  });
  arrangeAll();
  open(location.hash);
  addEventListener("hashchange", () => open(location.hash));
  new MutationObserver(arrangeAll).observe(main, { childList: true, subtree: true });
})();
