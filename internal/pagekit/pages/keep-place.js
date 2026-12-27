// keepPlace calls swap, which puts new content in the element content, and
// then puts the reader back where they were in it: the focus is on the same
// control, each box scrolled sideways or down is scrolled as far, and what
// was opened is open. swap may arrange the new content, too; what the shell's
// observers make of it, such as the tabs and the dropdowns, is waited for.
//
// The same element of the new content is the one with its id. Without an id
// it is the one with the same address or text, among those of its kind in the
// same table row, or in the same part of the page that has an id; the row is
// the one of the same name, its first cell's. A control that is gone leaves the
// focus on the one now in its place, if there is one.
function keepPlace(content, swap) {
  const textOf = (element) => element.textContent.trim();
  const rowName = (row) => {
    const cell = row.cells[0];
    return cell ? textOf(cell.querySelector("strong, a") || cell) : "";
  };
  // A dropdown's button is made anew by select.js, for the select beside it.
  const itself = (element) => (element.matches("button.select") ? element.closest(".select-wrap").querySelector("select") : element);
  const nameOf = (element) => element.getAttribute("href") || element.getAttribute("name") || (element.matches("a, button, summary") ? textOf(element) : "");
  function placeOf(element) {
    const row = element.closest("tr"), part = (row || element).parentElement.closest("[id]");
    const within = part && content.contains(part) ? part.id : "", scope = within ? part : content;
    const rows = row ? [...scope.querySelectorAll("tr")].filter((each) => rowName(each) === rowName(row)) : [];
    const kind = element.localName, name = nameOf(element);
    const alike = [...(row || scope).querySelectorAll(kind)];
    return {
      id: element.id, within, kind, name, at: alike.indexOf(element),
      nth: alike.filter((each) => nameOf(each) === name).indexOf(element),
      row: row && {name: rowName(row), nth: rows.indexOf(row)},
    };
  }
  function find(place) {
    if (place.id) return document.getElementById(place.id);
    const scope = place.within ? document.getElementById(place.within) : content;
    if (!scope) return null;
    const box = place.row ? [...scope.querySelectorAll("tr")].filter((each) => rowName(each) === place.row.name)[place.row.nth] : scope;
    if (!box) return null;
    const alike = [...box.querySelectorAll(place.kind)];
    return alike.filter((each) => nameOf(each) === place.name)[place.nth] || alike[place.at] || null;
  }
  const active = document.activeElement;
  const focused = active && active !== content && content.contains(active) ? itself(active) : null;
  // A box that is a stop of the Tab order only because it scrolls has what made
  // it one from the shell, which marks the new box after the focus is put back.
  const stop = focused && focused.dataset.scrollStop
    ? ["tabindex", "role", "aria-label", "data-scroll-stop"].filter((name) => focused.hasAttribute(name)).map((name) => [name, focused.getAttribute(name)]) : [];
  const focus = focused && {place: placeOf(focused), visible: active.matches(":focus-visible"), stop};
  const opened = [...content.querySelectorAll("details[open]")].map(placeOf);
  const scrolled = [...content.querySelectorAll(".scroll, pre")].filter((box) => box.scrollLeft || box.scrollTop)
    .map((box) => ({place: placeOf(box), left: box.scrollLeft, top: box.scrollTop}));
  swap();
  for (const place of opened) {
    const details = find(place);
    if (details) details.open = true;
  }
  queueMicrotask(() => {
    for (const {place, left, top} of scrolled) {
      const box = find(place);
      if (box) box.scrollTo({left, top, behavior: "instant"});
    }
    // swap may have given the focus itself, as a filter's box keeps its caret.
    if (!focus || content.contains(document.activeElement)) return;
    const control = find(focus.place);
    if (!control) return;
    for (const [name, value] of focus.stop) control.setAttribute(name, value);
    control.focus({preventScroll: true, focusVisible: focus.visible});
  });
}
