// The pages' own tooltip, in OTEL SwissKnife's style, in place of the
// browser's: a small card above what the pointer rests on, or what the
// keyboard focuses, with its title, or an SVG shape's <title>. The title
// is taken off while the card shows, so the browser does not show its own
// as well, and put back when it hides. On a touch screen, which has no
// hover, a tap shows the title of an element marked data-tap-title, and a
// second tap or one elsewhere hides it. Without JavaScript, the browser's own
// tooltip stays.
(() => {
  "use strict";
  const tip = document.createElement("div");
  tip.className = "tooltip";
  tip.setAttribute("role", "tooltip");
  tip.id = "page-tooltip";
  tip.hidden = true;
  document.body.append(tip);
  let shown = null, timer = 0;

  const find = (start) => {
    for (let e = start; e instanceof Element && e !== document.body; e = e.parentElement) {
      if (e === tip || e.closest(".listbox, dialog.palette")) return null;
      if (e.getAttribute("title")) return { el: e, text: e.getAttribute("title") };
      if (e instanceof SVGElement) {
        const title = [...e.children].find((c) => c.localName === "title");
        if (title && title.textContent.trim()) return { el: e, title, text: title.textContent };
      }
    }
    return null;
  };
  const hide = () => {
    clearTimeout(timer);
    if (!shown) return;
    const { el, title, text, described } = shown;
    // A title a script changed while the card showed is kept.
    if (title) { if (title.textContent === "") title.textContent = text; }
    else if (!el.hasAttribute("title")) el.setAttribute("title", text);
    if (described === null) el.removeAttribute("aria-describedby");
    else el.setAttribute("aria-describedby", described);
    tip.hidden = true;
    shown = null;
  };
  const show = (found) => {
    hide();
    // A description of the element's own stays, the card's after it.
    const described = found.el.getAttribute("aria-describedby");
    shown = { ...found, described };
    if (found.title) found.title.textContent = "";
    else found.el.removeAttribute("title");
    found.el.setAttribute("aria-describedby", described === null ? tip.id : described + " " + tip.id);
    tip.textContent = found.text;
    tip.hidden = false;
    const r = found.el.getBoundingClientRect(), w = tip.offsetWidth, h = tip.offsetHeight;
    tip.style.left = Math.max(8, Math.min(r.left + r.width / 2 - w / 2, innerWidth - w - 8)) + "px";
    tip.style.top = (r.top - h - 6 >= 8 ? r.top - h - 6 : r.bottom + 6) + "px";
  };

  document.addEventListener("pointerover", (event) => {
    if (event.pointerType !== "mouse") return;
    if (shown && (tip.contains(event.target) || shown.el.contains(event.target))) {
      clearTimeout(timer);
      return;
    }
    const found = find(event.target);
    if (!found) return;
    hide();
    timer = setTimeout(() => { if (found.el.isConnected) show(found); }, 350);
  });
  document.addEventListener("pointerout", (event) => {
    if (event.pointerType !== "mouse") return;
    const into = event.relatedTarget;
    if (shown && into instanceof Node && (shown.el.contains(into) || tip.contains(into))) return;
    if (!shown && into instanceof Node && find(into)) return;
    // A moment to cross the gap to the card, which can be read, and its text
    // selected, with the pointer on it (WCAG 1.4.13).
    clearTimeout(timer);
    if (shown) timer = setTimeout(hide, 150);
  });
  document.addEventListener("focusin", (event) => {
    const el = event.target;
    if (!(el instanceof Element) || !el.matches(":focus-visible")) return;
    const found = find(el);
    if (found && found.el === el) show(found);
  });
  // A tap takes the focus from where it was after the pointer comes up.
  document.addEventListener("focusout", () => { if (!shown || !shown.tapped) hide(); });
  let tapped = null;
  document.addEventListener("pointerdown", (event) => {
    if (tip.contains(event.target)) return;
    tapped = shown && shown.el;
    hide();
  });
  // A pointer that scrolls is cancelled, and never comes up. A click would
  // not do: Safari on iOS sends none from what is not a control.
  document.addEventListener("pointerup", (event) => {
    if (event.pointerType === "mouse" || !(event.target instanceof Element)) return;
    const el = event.target.closest("[data-tap-title][title]");
    if (el && el !== tapped) show({ el, text: el.getAttribute("title"), tapped: true });
  });
  document.addEventListener("keydown", (event) => { if (event.key === "Escape" && shown) hide(); });
  // A press with the keyboard may change what the title says.
  document.addEventListener("click", (event) => { if (event.detail === 0) hide(); });
  addEventListener("scroll", hide, true);
})();
