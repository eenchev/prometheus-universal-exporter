// Help popovers, in OTEL SwissKnife's style: a long explanation of a card
// sits in an element of the help class, and the script puts an ⓘ button
// beside the card's title (its section's, or the page head's, h1 or h2)
// that opens it as a popover by the button, on hover with a mouse, which
// leaving it closes, and on a click, a tap or a key, which keeps it open, with a Docs link when the
// element names one in data-doc. data-help="<id>" names another heading to
// put it beside, one of a part of the card. Esc, a click or tap outside it, a scroll
// of the page or another popover closes it. Without JavaScript the
// explanation stays where it is written, as a paragraph. A page's refresh
// swaps in new content, whose help elements are taken up as they come.
(() => {
  "use strict";
  let open = null;
  // The ⓘ icon, drawn with DOM calls: the pages write no HTML from script.
  // The SVG namespace is read off an svg element of the page, the theme
  // button's, which the browser put in it; without one the icon is text.
  const anSVG = document.querySelector("svg");
  const svgNS = anSVG && anSVG.namespaceURI;
  function icon() {
    if (!svgNS) return document.createTextNode("ⓘ");
    const svg = document.createElementNS(svgNS, "svg");
    for (const [k, v] of [["width", "14"], ["height", "14"], ["viewBox", "0 0 16 16"], ["aria-hidden", "true"]]) svg.setAttribute(k, v);
    const part = (name, attrs) => {
      const el = document.createElementNS(svgNS, name);
      for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
      svg.append(el);
    };
    part("circle", { cx: "8", cy: "8", r: "6.5", fill: "none", stroke: "currentColor", "stroke-width": "1.3" });
    part("path", { d: "M8 7.2v4", stroke: "currentColor", "stroke-width": "1.5", "stroke-linecap": "round" });
    part("circle", { cx: "8", cy: "4.9", r: "0.9", fill: "currentColor" });
    return svg;
  }
  let made = 0;

  // A popover opened by hover closes once the pointer has left both the
  // button and the popover; a moment's wait lets it cross the gap between
  // them, and lets a pointer passing over the button open nothing.
  let timer = 0;
  const soon = (then, wait) => { clearTimeout(timer); timer = setTimeout(then, wait); };
  const leave = (event) => { if (event.pointerType === "mouse") soon(() => { if (open && !open.kept) close(false); }, 200); };

  function close(focus) {
    clearTimeout(timer);
    if (!open) return;
    const { button, pop } = open;
    pop.hidden = true;
    button.setAttribute("aria-expanded", "false");
    open = null;
    if (focus) button.focus();
  }
  function place(button, pop) {
    const r = button.getBoundingClientRect();
    // Under the button, or above it where only that side holds it whole.
    // Where neither does, it takes the larger side and its text scrolls: a
    // scroll of the page would close it.
    pop.style.maxHeight = "";
    const below = innerHeight - r.bottom - 12, above = r.top - 12, height = pop.offsetHeight;
    const under = height <= below || (height > above && below >= above);
    pop.style.maxHeight = Math.max(under ? below : above, 80) + "px";
    pop.style.top = (under ? r.bottom + 4 : Math.max(8, r.top - 4 - pop.offsetHeight)) + "px";
    pop.style.left = Math.max(8, Math.min(r.left, innerWidth - pop.offsetWidth - 8)) + "px";
  }
  function show(button, pop, kept) {
    close(false);
    pop.hidden = false;
    place(button, pop);
    button.setAttribute("aria-expanded", "true");
    open = { button, pop, kept };
  }

  function addDoc(pop, href) {
    const doc = document.createElement("a");
    doc.className = "popover-doc";
    doc.href = href;
    doc.target = "_blank";
    doc.rel = "noreferrer";
    const pointer = document.createElement("span");
    pointer.setAttribute("aria-hidden", "true");
    pointer.textContent = "→";
    doc.append("Docs ", pointer);
    pop.append(doc);
  }
  function take(help) {
    const card = help.closest("section, .page-head, .card");
    const heading = help.dataset.help ? document.getElementById(help.dataset.help) : card && card.querySelector("h1, h2");
    if (!heading || help.dataset.helpTaken) return;
    help.dataset.helpTaken = "1";
    // A heading has one ⓘ: a second explanation of it is another paragraph
    // of the first's popover, above its Docs link.
    const first = taken.find((t) => t.heading === heading && t.button.isConnected);
    if (first) {
      const text = document.createElement("div");
      text.append(...help.childNodes);
      const doc = first.pop.querySelector(".popover-doc");
      first.pop.insertBefore(text, doc);
      if (!doc && help.dataset.doc) addDoc(first.pop, help.dataset.doc);
      help.remove();
      return;
    }
    const id = help.id || "help-" + ++made;
    help.id = id;
    const title = heading.textContent.trim();
    const pop = help;
    // The text is one block of the popover, beside its Docs link.
    const text = document.createElement("div");
    text.append(...pop.childNodes);
    pop.append(text);
    pop.classList.add("popover");
    pop.setAttribute("role", "dialog");
    pop.setAttribute("aria-label", "About " + title);
    pop.hidden = true;
    if (pop.dataset.doc) addDoc(pop, pop.dataset.doc);
    const button = document.createElement("button");
    button.type = "button";
    button.className = "help-btn";
    button.append(icon());
    button.setAttribute("aria-label", "About " + title);
    button.setAttribute("aria-expanded", "false");
    button.setAttribute("aria-controls", id);
    // A click on the button of a popover the pointer opened keeps it open.
    button.addEventListener("click", () => {
      if (!open || open.pop !== pop) show(button, pop, true);
      else if (open.kept) close(false);
      else open.kept = true;
    });
    button.addEventListener("pointerenter", (event) => {
      if (event.pointerType !== "mouse") return;
      if (open && open.pop === pop) clearTimeout(timer);
      else soon(() => { if (button.isConnected) show(button, pop, false); }, 120);
    });
    button.addEventListener("pointerleave", leave);
    pop.addEventListener("pointerenter", () => clearTimeout(timer));
    pop.addEventListener("pointerleave", leave);
    // The popover goes to the body, so a card that clips its content does
    // not cut it, and a refresh that swaps the card closes it.
    const holder = document.createElement("span");
    holder.className = "help";
    holder.append(button);
    heading.append(holder);
    document.body.append(pop);
    taken.push({ button, pop, heading });
  }
  // A refresh that swaps a heading away takes its popover too.
  const taken = [];
  function prune() {
    for (let i = taken.length - 1; i >= 0; i--) {
      const { button, pop } = taken[i];
      if (button.isConnected) continue;
      if (open && open.pop === pop) close(false);
      pop.remove();
      taken.splice(i, 1);
    }
  }
  const takeAll = (root) => { for (const help of root.querySelectorAll("[data-help]")) take(help); };
  takeAll(document);
  new MutationObserver((changes) => {
    for (const change of changes) for (const node of change.addedNodes) {
      if (node instanceof Element) { if (node.matches("[data-help]")) take(node); takeAll(node); }
    }
    prune();
  }).observe(document.body, { childList: true, subtree: true });

  document.addEventListener("keydown", (event) => { if (event.key === "Escape" && open) close(true); });
  document.addEventListener("pointerdown", (event) => {
    if (open && !open.pop.contains(event.target) && !open.button.contains(event.target)) close(false);
  });
  // A fixed popover does not move with the page, so a scroll closes it.
  addEventListener("scroll", (event) => { if (open && !(event.target instanceof Node && open.pop.contains(event.target))) close(false); }, true);
  addEventListener("resize", () => close(false));
})();
