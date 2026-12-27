(() => {
  "use strict";
  const $ = (id) => document.getElementById(id);
  const sidebar = $("sidebar"), backdrop = $("sidebar-backdrop"), menu = $("menu-btn"), main = $("main");
  if (!sidebar || !main) return;

  // The ☰ button. On a wide screen it folds the sidebar away and back,
  // which the browser keeps (ThemeHead applies it before the page is first
  // drawn). On a narrow one the sidebar opens over the page as a drawer below
  // the top bar; the ☰ button again, a tap or click anywhere outside it, Esc
  // or a pick closes it.
  const root = document.documentElement;
  const narrow = window.matchMedia("(max-width: 56.25em)");
  const isOpen = () => sidebar.classList.contains("open");
  function expanded() {
    if (menu) menu.setAttribute("aria-expanded", String(narrow.matches ? isOpen() : !root.classList.contains("side-folded")));
  }
  // The drawer starts where the top bar ends on the screen, now and as the
  // page scrolls or the bar wraps.
  const bar = document.querySelector("header.top");
  function place() {
    if (bar) root.style.setProperty("--bar-bottom", Math.max(bar.getBoundingClientRect().bottom, 0) + "px");
  }
  function drawer(open) {
    if (open) place();
    sidebar.classList.toggle("open", open);
    if (backdrop) backdrop.classList.toggle("open", open);
    // The page under the open drawer is out of the keyboard's way, which
    // would go on behind it, and a screen reader's.
    main.inert = open;
    expanded();
    if (open) {
      const first = sidebar.querySelector("a");
      if (first) first.focus({preventScroll: true});
    } else if (menu && sidebar.contains(document.activeElement)) {
      menu.focus({preventScroll: true});
    }
  }
  function fold(folded) {
    root.classList.toggle("side-folded", folded);
    try { localStorage.setItem("@@pagekit.SidebarFoldedKey@@", folded ? "1" : "0"); } catch (error) { /* not kept */ }
    expanded();
  }
  if (menu) {
    menu.title = "Show or hide the sidebar";
    menu.addEventListener("click", () => {
      if (narrow.matches) drawer(!isOpen());
      else fold(!root.classList.contains("side-folded"));
    });
  }
  // The backdrop covers the page below the top bar; a tap or click on the
  // bar outside the ☰ button closes the drawer, too.
  if (backdrop) backdrop.addEventListener("click", () => drawer(false));
  if (bar) bar.addEventListener("click", (event) => { if (isOpen() && !(menu && menu.contains(event.target))) drawer(false); });
  for (const type of ["scroll", "resize"]) window.addEventListener(type, () => { if (isOpen()) place(); }, {passive: true});
  sidebar.addEventListener("click", (event) => { if (event.target.closest("a") && isOpen()) drawer(false); });
  // Grown past the drawer's width, the sidebar is the folded or shown one.
  narrow.addEventListener("change", () => { if (!narrow.matches && isOpen()) drawer(false); else expanded(); });
  expanded();
  document.addEventListener("keydown", (event) => {
    if (event.key !== "Escape" || !isOpen() || document.querySelector("dialog[open]")) return;
    drawer(false);
  });

  // A control whose tooltip names a shortcut has a Mac's own in
  // data-title-mac.
  if (root.classList.contains("mac")) {
    for (const el of document.querySelectorAll("[data-title-mac]")) el.title = el.dataset.titleMac;
  }

  // The skip link moves the focus to the content.
  const skip = document.querySelector(".skip-link");
  if (skip) skip.addEventListener("click", (event) => { event.preventDefault(); main.focus(); main.scrollIntoView(); });

  // The command palette: ⌘K or Ctrl+K finds every page, view and endpoint
  // that the top bar and the sidebar link, as one types. ↑ and ↓ move,
  // Enter opens, Esc closes and gives the focus back.
  if (typeof HTMLDialogElement !== "function") return;
  const palette = document.createElement("dialog");
  palette.className = "palette";
  palette.setAttribute("aria-label", "Go to a page");
  const input = document.createElement("input");
  input.type = "search";
  input.placeholder = "Go to a page, a view or an endpoint";
  input.setAttribute("aria-label", "Go to a page, a view or an endpoint");
  input.setAttribute("role", "combobox");
  input.setAttribute("aria-controls", "palette-list");
  input.setAttribute("aria-expanded", "true");
  input.autocomplete = "off";
  input.spellcheck = false;
  const list = document.createElement("ul");
  list.id = "palette-list";
  list.setAttribute("role", "listbox");
  const foot = document.createElement("div");
  foot.className = "palette-foot";
  foot.textContent = "↑ ↓ to move, Enter to open, Esc to close";
  palette.append(input, list, foot);
  document.body.append(palette);
  let items = [], shown = [], at = 0;
  function gather() {
    const out = [];
    const add = (link, group) => {
      const text = link.textContent.trim();
      if (text && link.href && !out.some((i) => i.href === link.href)) out.push({text, href: link.href, group, link});
    };
    for (const link of document.querySelectorAll("header.top .chips a")) add(link, "Page");
    for (const block of sidebar.querySelectorAll("[data-group]")) {
      for (const link of block.querySelectorAll("a")) add(link, block.dataset.group);
    }
    for (const link of document.querySelectorAll("header.top .top-controls a")) add(link, "Link");
    return out;
  }
  function draw() {
    const needle = input.value.trim().toLowerCase();
    shown = items.filter((i) => (i.text + " " + i.group).toLowerCase().includes(needle));
    at = Math.min(at, Math.max(shown.length - 1, 0));
    list.replaceChildren(...shown.map((item, i) => {
      const li = document.createElement("li");
      li.id = "palette-" + i;
      li.setAttribute("role", "option");
      li.setAttribute("aria-selected", String(i === at));
      const name = document.createElement("span");
      name.textContent = item.text;
      const group = document.createElement("span");
      group.className = "group";
      group.textContent = item.group;
      li.append(name, group);
      li.addEventListener("click", () => go(item));
      return li;
    }));
    if (shown.length === 0) {
      const none = document.createElement("li");
      none.className = "no-match";
      none.setAttribute("role", "option");
      none.setAttribute("aria-disabled", "true");
      none.setAttribute("aria-selected", "false");
      none.textContent = "No match";
      list.append(none);
    }
    if (shown.length) input.setAttribute("aria-activedescendant", "palette-" + at);
    else input.removeAttribute("aria-activedescendant");
    const active = list.children[at];
    if (active) active.scrollIntoView({block: "nearest"});
  }
  // The link itself is followed, so it opens where a click on it would.
  function go(item) {
    palette.close();
    item.link.click();
  }
  function open() {
    items = gather();
    input.value = "";
    at = 0;
    draw();
    palette.showModal();
    input.focus();
  }
  input.addEventListener("input", () => { at = 0; draw(); });
  input.addEventListener("keydown", (event) => {
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault();
      if (shown.length) at = (at + (event.key === "ArrowDown" ? 1 : shown.length - 1)) % shown.length;
      draw();
    } else if (event.key === "Enter" && shown[at]) {
      event.preventDefault();
      go(shown[at]);
    }
  });
  palette.addEventListener("click", (event) => { if (event.target === palette) palette.close(); });
  document.addEventListener("keydown", (event) => {
    if (event.key.toLowerCase() !== "k" || !(event.metaKey || event.ctrlKey) || event.altKey) return;
    event.preventDefault();
    if (palette.open) palette.close();
    else if (!document.querySelector("dialog[open]")) open();
  });
})();
// A box that scrolls, a wide table on a phone or a long text, is a stop of the
// Tab order when nothing in it is, so the keyboard can scroll it with the
// arrow keys (WCAG 2.1.1); it is named by the heading above it. It is checked
// again when the window is resized, which makes a box overflow or not, and
// when a page's refresh puts new content in.
(() => {
  const focusable = "a[href], button, input, select, textarea, summary, [tabindex]";
  const mark = () => {
    for (const box of document.querySelectorAll(".scroll, .table-wrap, .table-box, pre")) {
      const scrolls = box.scrollWidth > box.clientWidth || box.scrollHeight > box.clientHeight;
      const own = box.dataset.scrollStop === "1";
      if (scrolls && (own || !box.querySelector(focusable))) {
        if (own) continue;
        box.tabIndex = 0;
        box.dataset.scrollStop = "1";
        if (!box.hasAttribute("role")) box.setAttribute("role", "region");
        const headings = [...box.closest("section, .card")?.querySelectorAll("h2, h3, h4") || []];
        const heading = headings.filter((each) => each.compareDocumentPosition(box) & Node.DOCUMENT_POSITION_FOLLOWING).pop() || headings[0];
        if (!box.hasAttribute("aria-label") && !box.hasAttribute("aria-labelledby")) box.setAttribute("aria-label", heading ? heading.textContent.trim() : "Scrolling content");
      } else if (own && !scrolls) {
        box.removeAttribute("tabindex");
        delete box.dataset.scrollStop;
      }
    }
  };
  mark();
  let pending = 0;
  const later = () => { cancelAnimationFrame(pending); pending = requestAnimationFrame(mark); };
  addEventListener("resize", later);
  new MutationObserver(later).observe(document.body, { childList: true, subtree: true });
})();
