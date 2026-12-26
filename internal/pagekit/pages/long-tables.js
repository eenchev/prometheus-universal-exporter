// A long table shows its first ROWS rows, and a button under it shows the
// next ROWS at each press, with how many of the rows are shown. It holds for
// every table of the page's main element that has column headings, whoever
// writes its rows: a refresh, a sort or a filter, whose hidden rows are not
// counted. A table of facts, a name and a value a row, has no column headings
// and stays whole. A row marked data-with-previous belongs to the row before
// it, and shows with it. How far a table with an id was extended is kept over
// a refresh, which swaps the table. A link to a row beyond those shown
// extends the table to it. Without JavaScript every row shows.
(() => {
  "use strict";
  const ROWS = 15;
  const main = document.querySelector("main");
  if (!main) return;
  const byID = new Map(), byTable = new WeakMap(), bars = new Map();
  const limitOf = (table) => (table.id ? byID.get(table.id) : byTable.get(table)) || ROWS;
  const setLimit = (table, limit) => { if (table.id) byID.set(table.id, limit); else byTable.set(table, limit); };
  // recordsOf are the table's rows that a filter leaves, each with those that
  // belong to it.
  function recordsOf(table) {
    const records = [];
    for (const body of table.tBodies) {
      if (body.hidden || body.getAttribute("aria-hidden") === "true") continue;
      for (const row of body.rows) {
        if (row.hidden) continue;
        if ("withPrevious" in row.dataset && records.length > 0) records[records.length - 1].push(row);
        else records.push([row]);
      }
    }
    return records;
  }
  // The box that a wide table scrolls in: the button goes under it.
  const boxOf = (table) => (table.parentElement.matches(".scroll, .table-wrap, .table-box, .rows, .pick-table-box") ? table.parentElement : table);
  function barOf(table) {
    const bar = document.createElement("div"), button = document.createElement("button"), count = document.createElement("span");
    bar.className = "more-rows";
    button.type = "button";
    count.className = "muted";
    bar.append(button, count);
    button.addEventListener("click", () => {
      const from = limitOf(table);
      setLimit(table, from + ROWS);
      arrange(table);
      // With no more to show the button goes, and the focus goes on to the
      // first of the rows it showed.
      const first = recordsOf(table)[from];
      if (!bar.hidden || !first) return;
      first[0].tabIndex = -1;
      first[0].focus({ preventScroll: true });
    });
    return { bar, button, count };
  }
  const say = (element, text) => { if (element.textContent !== text) element.textContent = text; };
  // arrange changes only what is not so already: what it changes calls the
  // observer again.
  function arrange(table) {
    const records = recordsOf(table), limit = limitOf(table);
    records.forEach((rows, i) => { for (const row of rows) if (row.hasAttribute("data-beyond") !== i >= limit) row.toggleAttribute("data-beyond", i >= limit); });
    let made = bars.get(table);
    if (!made && records.length <= limit) return;
    if (!made) bars.set(table, made = barOf(table));
    const box = boxOf(table), hide = records.length <= limit || box.hidden || table.hidden;
    if (box.nextSibling !== made.bar) box.after(made.bar);
    if (made.bar.hidden !== hide) made.bar.hidden = hide;
    if (hide) return;
    say(made.button, "Show " + Math.min(ROWS, records.length - limit) + " more");
    say(made.count, limit + " of " + records.length + " rows shown");
  }
  function arrangeAll() {
    for (const [table, { bar }] of bars) if (!main.contains(table)) { bar.remove(); bars.delete(table); }
    for (const table of main.querySelectorAll("table")) if (table.tHead) arrange(table);
  }
  function showLinked() {
    let id = location.hash.slice(1);
    try { id = decodeURIComponent(id); } catch { return; }
    const linked = id && document.getElementById(id), row = linked && linked.closest("tr[data-beyond]");
    if (!row) return;
    const table = row.closest("table"), at = recordsOf(table).findIndex((rows) => rows.includes(row));
    if (at < 0) return;
    setLimit(table, Math.ceil((at + 1) / ROWS) * ROWS);
    arrange(table);
    linked.scrollIntoView();
  }
  arrangeAll();
  showLinked();
  addEventListener("hashchange", showLinked);
  new MutationObserver(arrangeAll).observe(main, { childList: true, subtree: true, attributes: true, attributeFilter: ["hidden"] });
})();
