// The rows of a name and a value that the collectors page (collectors.html)
// places in its script (pageParts).
//
// The headers of a pasted response and the probe parameters are each a list
// of rows, a name and a value with × to remove the row, and a button to add
// one. A row left blank is not sent, and one with a value and no name, or a
// name the server would refuse, is marked on the row, with why, and the run
// not sent; the server checks again whatever it is sent. What is typed is
// put in with value and textContent alone, never as HTML.
let rowIds = 0;
function editor(rowsBox, addButton, noun, check, hint, names) {
  const rows = [];
  const title = noun[0].toUpperCase() + noun.slice(1);
  const relabel = () => rows.forEach((row, i) => {
    row.name.setAttribute("aria-label", title + " name " + (i + 1));
    row.value.setAttribute("aria-label", title + " value " + (i + 1));
    row.remove.setAttribute("aria-label", "Remove " + noun + " " + (i + 1));
  });
  let marked = false;
  // messageOf is why the row at i is wrong, or "".
  const messageOf = (i) => {
    const name = rows[i].name.value.trim(), value = rows[i].value.value;
    if (name === "" && value !== "") return "A " + noun + " needs a name: give one, or clear the value.";
    if (name === "") return "";
    return check(name, rows.slice(0, i).map((before) => before.name.value.trim()), rows.map((each) => each.name.value.trim()));
  };
  // validate marks every row that is wrong and returns the first input to
  // put right, or null.
  const validate = () => {
    let first = null;
    marked = false;
    rows.forEach((row, i) => {
      const message = messageOf(i);
      row.error.textContent = message;
      row.error.hidden = message === "";
      if (message === "") {
        row.name.removeAttribute("aria-invalid");
        row.name.removeAttribute("aria-describedby");
      } else {
        row.name.setAttribute("aria-invalid", "true");
        row.name.setAttribute("aria-describedby", row.error.id);
        marked = true;
        if (first === null) first = row.name;
      }
    });
    return first;
  };
  const add = (name = "", value = "", focus = false) => {
    const item = document.createElement("div"), line = document.createElement("div"), fields = document.createElement("div");
    item.className = "kv-item";
    line.className = "kv-row";
    fields.className = "kv-fields";
    const row = { item, name: document.createElement("input"), value: document.createElement("input"), remove: document.createElement("button"), error: document.createElement("p") };
    for (const input of [row.name, row.value]) {
      input.type = "text";
      input.autocomplete = "off";
      input.spellcheck = false;
      input.addEventListener("input", () => { if (marked) validate(); });
      input.addEventListener("change", validate);
    }
    row.name.className = "kv-name";
    row.name.placeholder = "Name";
    if (names) row.name.setAttribute("list", names);
    row.name.value = name;
    row.value.className = "kv-value";
    row.value.value = value;
    row.value.placeholder = hint(name.trim());
    row.name.addEventListener("input", () => { row.value.placeholder = hint(row.name.value.trim()); });
    // Enter in the last row's value adds a row.
    row.value.addEventListener("keydown", (event) => {
      if (event.key !== "Enter" || event.ctrlKey || event.metaKey || rows[rows.length - 1] !== row) return;
      event.preventDefault();
      add("", "", true);
    });
    row.remove.type = "button";
    row.remove.className = "secondary kv-remove";
    row.remove.textContent = "\u00d7";
    row.remove.addEventListener("click", () => {
      const at = rows.indexOf(row);
      rows.splice(at, 1);
      item.remove();
      relabel();
      validate();
      // Focus stays in the list: on the row that took this one's place,
      // the one before it, or the button that adds one.
      const next = rows[at] || rows[at - 1];
      (next ? next.name : addButton).focus();
    });
    row.error.className = "kv-error";
    row.error.id = "kv-error-" + ++rowIds;
    row.error.hidden = true;
    fields.append(row.name, row.value);
    line.append(fields, row.remove);
    item.append(line, row.error);
    rowsBox.append(item);
    rows.push(row);
    relabel();
    if (focus) row.name.focus();
    return row;
  };
  addButton.addEventListener("click", () => add("", "", true));
  return {
    rows, add, validate,
    // wrong is whether a row is wrong, marking none: what is copied is made
    // as the visitor types, and a row is marked as the run marks it.
    wrong: () => rows.some((row, i) => messageOf(i) !== ""),
    clear: () => { rows.length = 0; rowsBox.replaceChildren(); },
    // values are the rows filled in, name to its values in the order of the
    // rows; same (a name) is the name a later row's is given as, so that two
    // that differ only as same says are one name repeated.
    values: (same) => {
      const out = {}, spelt = new Map();
      for (const row of rows) {
        const name = row.name.value.trim();
        if (name === "") continue;
        const key = spelt.get(same(name)) ?? name;
        spelt.set(same(name), key);
        (out[key] ||= []).push(row.value.value);
      }
      // One value is sent as a string, more as a list.
      for (const name of Object.keys(out)) if (out[name].length === 1) out[name] = out[name][0];
      return out;
    },
  };
}
// withoutEmpty is values (an editor's) less those left empty: a parameter
// without a value takes its default, and is not sent.
const withoutEmpty = (values) => {
  const out = {};
  for (const [name, given] of Object.entries(values)) {
    const kept = [given].flat().filter((value) => value !== "");
    if (kept.length > 0) out[name] = kept.length === 1 ? kept[0] : kept;
  }
  return out;
};
// A probe parameter is given once, as /probe takes it, but header_<name>,
// every value of which is forwarded; target, collector and debug are the
// page's own.
const headerParam = (name) => name.length > 7 && name.slice(0, 7).toLowerCase() === "header_";
const paramCheck = (name, before, all) => {
  if (name === "target" || name === "collector" || name === "debug") return name + " is one the page sets itself.";
  if (headerParam(name) || !before.includes(name)) return "";
  return "Probe parameter " + name + " is given " + all.filter((other) => other === name).length + " times; give it once.";
};
