// The pages' own dropdown, in place of the browser's menu, as OTEL
// SwissKnife's Select: a button that keeps the focus (the WAI-ARIA
// select-only combobox) and a list of the options under it. The <select>
// stays in the page, hidden, and remains what a form sends, what a page's
// script reads and sets, and what fires change; the button follows it.
// Without JavaScript the <select> shows as it is.
//
// Keys on the button: ↓ ↑ Home End Enter and Space open the list. In the
// open list: ↓ ↑ Home End move, Enter Space and Tab choose, Esc closes. A
// typed letter goes to the next option that starts with it, open or not.
//
// A list of more than SEARCH_MIN options opens with a filter box at its top,
// focused where there is a mouse (not on a touch screen, where it would open
// the keyboard at once): typing keeps the options whose label holds the
// text, in any case, and ↓ ↑ Enter Tab and Esc work there as on the button.
(() => {
  "use strict";
  const LIST_MAX = 280;
  const SEARCH_MIN = 8;
  const finePointer = matchMedia("(pointer: fine)");
  const proto = HTMLSelectElement.prototype;
  const valueOf = Object.getOwnPropertyDescriptor(proto, "value");
  const indexOf = Object.getOwnPropertyDescriptor(proto, "selectedIndex");
  let count = 0, shown = null;

  const enhance = (select) => {
    if (select.multiple || select.size > 1 || "enhanced" in select.dataset) return;
    select.dataset.enhanced = "";
    const id = "select-" + ++count;
    const wrap = document.createElement("span");
    wrap.className = "select-wrap";
    const button = document.createElement("button");
    button.type = "button";
    button.className = "select";
    button.id = id;
    button.setAttribute("role", "combobox");
    button.setAttribute("aria-haspopup", "listbox");
    button.setAttribute("aria-expanded", "false");
    const sizer = document.createElement("span");
    sizer.className = "select-sizer";
    button.append(sizer);
    const list = document.createElement("span");
    list.className = "listbox";
    list.hidden = true;
    // The filter box stays at the list's top; the options are drawn in
    // items, under it.
    const searchBox = document.createElement("span");
    searchBox.className = "select-search";
    searchBox.hidden = true;
    const search = document.createElement("input");
    search.type = "search";
    search.placeholder = "Filter";
    search.autocomplete = "off";
    search.spellcheck = false;
    search.setAttribute("aria-label", "Filter the options");
    search.setAttribute("role", "combobox");
    search.setAttribute("aria-autocomplete", "list");
    search.setAttribute("aria-expanded", "true");
    search.setAttribute("aria-controls", id + "-list");
    searchBox.append(search);
    const items = document.createElement("span");
    items.className = "listbox-items";
    items.id = id + "-list";
    items.setAttribute("role", "listbox");
    list.append(searchBox, items);
    select.before(wrap);
    wrap.append(button, list, select);
    select.classList.add("select-native");
    select.tabIndex = -1;
    select.setAttribute("aria-hidden", "true");
    // A label for the select names the button; one around both does so
    // itself, the button being the first control in it.
    const named = [...select.labels].filter((label) => !label.contains(button));
    named.forEach((label, i) => {
      if (!label.id) label.id = id + "-label-" + i;
      label.addEventListener("click", (event) => { if (!wrap.contains(event.target)) { event.preventDefault(); button.focus(); } });
    });
    if (named.length) button.setAttribute("aria-labelledby", named.map((label) => label.id).join(" ") + " " + id);
    else if (select.hasAttribute("aria-label")) button.setAttribute("aria-label", select.getAttribute("aria-label"));

    let active = 0, typed = "", typedAt = 0, filter = "";
    const options = () => [...select.options];
    const searchable = () => select.options.length > SEARCH_MIN;
    const shownOption = (i) => { const o = select.options[i]; return !!o && (filter === "" || o.label.toLowerCase().includes(filter)); };
    const usable = (i) => { const o = select.options[i]; return o && shownOption(i) && !o.disabled && !(o.parentElement instanceof HTMLOptGroupElement && o.parentElement.disabled); };
    const step = (i, dir) => { for (let j = i + dir; j >= 0 && j < select.options.length; j += dir) if (usable(j)) return j; return i; };
    // One letter goes on to the next option; more of a text may leave the
    // option that the text so far found.
    const match = (from, text) => {
      const all = options(), t = text.toLowerCase();
      for (let k = text.length > 1 ? 0 : 1; k <= all.length; k++) { const j = (from + k) % all.length; if (usable(j) && all[j].label.toLowerCase().startsWith(t)) return j; }
      return -1;
    };

    // sync draws the button from the select: its option shown, the widest
    // one setting its width, and whether it is disabled or hidden.
    const sync = () => {
      const cur = select.selectedIndex;
      sizer.replaceChildren(...options().map((o, i) => {
        const s = document.createElement("span");
        s.textContent = o.label;
        if (i !== cur) s.className = "hide";
        return s;
      }));
      button.disabled = select.disabled;
      wrap.hidden = select.hidden;
      if (select.title) button.title = select.title; else button.removeAttribute("title");
      if (!list.hidden) draw();
    };
    const option = (o, i) => {
      const item = document.createElement("span");
      item.id = id + "-" + i;
      item.dataset.i = i;
      item.setAttribute("role", "option");
      item.setAttribute("aria-selected", String(i === select.selectedIndex));
      if (!usable(i)) item.setAttribute("aria-disabled", "true");
      if (i === active) item.className = "active";
      const check = document.createElement("span");
      check.className = "check";
      check.setAttribute("aria-hidden", "true");
      check.textContent = i === select.selectedIndex ? "✓" : "";
      item.append(check, o.label);
      return item;
    };
    const draw = () => {
      let i = 0;
      const drawn = [...select.children].flatMap((child, g) => {
        if (child instanceof HTMLOptionElement) { const k = i++; return shownOption(k) ? [option(child, k)] : []; }
        if (!(child instanceof HTMLOptGroupElement)) return [];
        const group = document.createElement("span");
        group.setAttribute("role", "group");
        const head = document.createElement("span");
        head.className = "group-label";
        head.id = id + "-group-" + g;
        head.textContent = child.label;
        group.setAttribute("aria-labelledby", head.id);
        const kids = [...child.children].filter((o) => o instanceof HTMLOptionElement).flatMap((o) => { const k = i++; return shownOption(k) ? [option(o, k)] : []; });
        if (kids.length === 0) return [];
        group.append(head, ...kids);
        return [group];
      });
      if (drawn.length === 0) {
        const none = document.createElement("span");
        none.className = "no-match";
        none.setAttribute("role", "option");
        none.setAttribute("aria-disabled", "true");
        none.setAttribute("aria-selected", "false");
        none.textContent = "No match";
        drawn.push(none);
      }
      items.replaceChildren(...drawn);
      const at = shownOption(active) ? id + "-" + active : "";
      for (const el of [button, search]) { if (at) el.setAttribute("aria-activedescendant", at); else el.removeAttribute("aria-activedescendant"); }
      const item = items.querySelector('[data-i="' + active + '"]');
      if (item) item.scrollIntoView({ block: "nearest" });
    };
    // place puts the list under the button, fixed, so a card that clips its
    // content does not cut it, or above it when there is no room below.
    const place = () => {
      const r = button.getBoundingClientRect(), below = innerHeight - r.bottom;
      list.style.left = Math.max(4, Math.min(r.left, innerWidth - r.width - 4)) + "px";
      list.style.minWidth = r.width + "px";
      if (below < LIST_MAX && r.top > below) {
        list.style.top = "";
        list.style.bottom = innerHeight - r.top + 4 + "px";
        list.style.maxHeight = Math.min(LIST_MAX, r.top - 8) + "px";
      } else {
        list.style.bottom = "";
        list.style.top = r.bottom + 4 + "px";
        list.style.maxHeight = Math.min(LIST_MAX, below - 8) + "px";
      }
    };
    const close = () => {
      if (list.hidden) return;
      list.hidden = true;
      button.setAttribute("aria-expanded", "false");
      button.removeAttribute("aria-controls");
      button.removeAttribute("aria-activedescendant");
      filter = "";
      if (shown === close) shown = null;
    };
    const open = () => {
      if (shown) shown();
      filter = "";
      search.value = "";
      searchBox.hidden = !searchable();
      active = Math.max(0, select.selectedIndex);
      place();
      list.hidden = false;
      button.setAttribute("aria-expanded", "true");
      button.setAttribute("aria-controls", items.id);
      draw();
      // Options wider than the button stay in the window.
      list.style.left = Math.max(4, Math.min(parseFloat(list.style.left), innerWidth - list.offsetWidth - 4)) + "px";
      shown = close;
      if (!searchBox.hidden && finePointer.matches) search.focus({ preventScroll: true });
    };
    // The filter keeps the active option when it still shows, else the
    // first that does.
    search.addEventListener("input", () => {
      filter = search.value.trim().toLowerCase();
      if (!usable(active)) active = step(-1, 1);
      if (!usable(active)) active = -1;
      draw();
    });
    search.addEventListener("keydown", (event) => {
      const k = event.key;
      if (k === "Escape") { event.preventDefault(); event.stopPropagation(); close(); button.focus(); return; }
      if (k === "Enter" || k === "Tab") { if (k === "Enter") event.preventDefault(); if (usable(active)) choose(active); else if (k === "Enter") { close(); button.focus(); } return; }
      const moves = { ArrowDown: () => step(active, 1), ArrowUp: () => step(active, -1) };
      if (moves[k]) { event.preventDefault(); active = usable(active) ? moves[k]() : step(-1, 1); draw(); }
    });
    search.addEventListener("blur", () => setTimeout(() => { if (document.activeElement !== button && document.activeElement !== search) close(); }));
    const choose = (i) => {
      close();
      button.focus();
      if (!usable(i) || i === select.selectedIndex) return;
      indexOf.set.call(select, i);
      sync();
      select.dispatchEvent(new Event("input", { bubbles: true }));
      select.dispatchEvent(new Event("change", { bubbles: true }));
    };

    let keyed = false;
    button.addEventListener("keydown", (event) => {
      const k = event.key, isOpen = !list.hidden;
      if (k === "Enter" || k === " ") keyed = true;
      const at = isOpen ? active : select.selectedIndex;
      if (k === "Escape" && isOpen) { event.preventDefault(); event.stopPropagation(); close(); return; }
      if (k === "Tab") { if (isOpen && usable(active)) choose(active); return; }
      if (!isOpen && ["Enter", " ", "ArrowDown", "ArrowUp", "Home", "End"].includes(k)) { event.preventDefault(); open(); return; }
      if (isOpen && (k === "Enter" || k === " " || (k === "ArrowUp" && event.altKey))) { event.preventDefault(); if (usable(active)) choose(active); else close(); return; }
      const moves = { ArrowDown: () => step(at, 1), ArrowUp: () => step(at, -1), Home: () => step(-1, 1), End: () => step(select.options.length, -1) };
      if (isOpen && moves[k]) { event.preventDefault(); active = moves[k](); draw(); return; }
      if (k.length !== 1 || event.ctrlKey || event.metaKey || event.altKey) return;
      // With a filter box, what is typed in the open list goes into it.
      if (isOpen && !searchBox.hidden && k !== " ") {
        event.preventDefault();
        search.focus({ preventScroll: true });
        search.value += k;
        search.dispatchEvent(new Event("input"));
        return;
      }
      const now = Date.now();
      typed = now - typedAt > 500 || typed === k ? k : typed + k;
      typedAt = now;
      const i = match(at, typed);
      if (i < 0) return;
      event.preventDefault();
      if (isOpen) { active = i; draw(); } else choose(i);
    });
    // The click that a key makes comes right after keyup: skip it.
    button.addEventListener("keyup", () => setTimeout(() => { keyed = false; }));
    button.addEventListener("click", () => { if (keyed) return; if (list.hidden) open(); else close(); });
    // A click in a <label> would click the button in it again.
    list.addEventListener("mousedown", (event) => { if (event.target !== search) event.preventDefault(); });
    list.addEventListener("click", (event) => {
      if (event.target === search) return;
      event.preventDefault();
      const item = event.target.closest("[data-i]");
      if (item) choose(Number(item.dataset.i));
    });
    list.addEventListener("mousemove", (event) => {
      const item = event.target.closest("[data-i]");
      if (item && usable(Number(item.dataset.i)) && Number(item.dataset.i) !== active) { active = Number(item.dataset.i); draw(); }
    });
    button.addEventListener("blur", () => setTimeout(() => { if (document.activeElement !== button && document.activeElement !== search) close(); }));

    // What a page's script does to the select shows on the button: a value
    // or an index set, options added or taken away, disabled or hidden.
    Object.defineProperty(select, "value", { configurable: true, get() { return valueOf.get.call(this); }, set(v) { valueOf.set.call(this, v); sync(); } });
    Object.defineProperty(select, "selectedIndex", { configurable: true, get() { return indexOf.get.call(this); }, set(v) { indexOf.set.call(this, v); sync(); } });
    select.focus = (options) => button.focus(options);
    select.addEventListener("change", sync);
    if (select.form) select.form.addEventListener("reset", () => setTimeout(sync));
    new MutationObserver(sync).observe(select, { childList: true, subtree: true, attributes: true, characterData: true });
    sync();
  };

  const within = (root) => { if (root.matches && root.matches("select")) enhance(root); if (root.querySelectorAll) root.querySelectorAll("select").forEach(enhance); };
  within(document.body);
  new MutationObserver((records) => { for (const r of records) r.addedNodes.forEach(within); }).observe(document.body, { childList: true, subtree: true });
  document.addEventListener("mousedown", (event) => { if (shown && !event.target.closest(".select-wrap")) shown(); });
  // A phone's keyboard, opened by the filter box, resizes the window: the
  // list stays open while its filter has the focus.
  addEventListener("resize", () => { if (shown && !(document.activeElement && document.activeElement.closest(".select-search"))) shown(); });
  addEventListener("scroll", (event) => { if (shown && !(event.target instanceof Element && event.target.closest(".listbox"))) shown(); }, true);
})();
