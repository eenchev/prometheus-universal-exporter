// Pick values, for the answers that are not a tree of jq's: a table of CSV or
// of SQL rows, the elements of XML and HTML, and plain text. Each is a source,
// as the page asks the same of any of them: what is at a path, which levels
// repeat, the labels that tell the series apart, a name, and the rule with
// the series it gives. The exporter's decoder read the answer (/debug/decode),
// but for SQL rows and plain text, which the page has as they are. None of it
// touches an element of the page; picklib_test.go runs it under Node.

// pickTree is the source of what jq and yq read, all of it in pick-lib.js.
const pickTree = (root) => ({
  kind: "tree", root,
  at: (path) => pickAt(root, path),
  levels: (path) => pickLevels(root, path),
  labels: (path, every, text) => pickLabels(root, path, every, text),
  valueOf: (path, every, label) => {
    const level = every[label.level];
    return label.level < 0 ? pickAt(root, label.path) : label.key ? path[level.at] : pickAt(root, [...path.slice(0, level.at + 1), ...label.path]);
  },
  pattern: pickPattern,
  fits: pickFits,
  shown: (path, every) => pickShownPath(pickPattern(path, every)),
  title: (path, level) => {
    const holder = pickPath("", path.slice(0, level.at)), key = path[level.at];
    return { title: "Series of " + (holder === "." ? "the answer" : holder), every: "Every " + (level.map ? "key" : "item") + " (" + level.count + ")", only: "Only " + (level.map ? key : "item " + (key + 1)) };
  },
  name: pickName,
  counter: pickCounter,
  rule: (path, pick) => pickRule(root, path, pick),
  read: pickReadPath,
});

// --- what the other sources share: all their values are texts ---

const pickUnlabelled = ["__name__", "le", "quantile", "job", "instance"];
// pickOffered makes labels of candidates, each the level it is of, its
// expression, the names it may have, best first, its value for the entry
// picked and its values in all the entries. Of each level the first that
// tells the entries apart is chosen.
function pickOffered(candidates, taken = []) {
  const used = new Set([...pickUnlabelled, ...taken]), chosen = new Set(), labels = [];
  const rank = (one) => pickRank(one.word || one.names[0] || "") + (one.numeric ? 100 : 0);
  const tells = (one) => one.values.every((value) => value !== undefined && value !== "") && new Set(one.values).size === one.values.length;
  const sorted = candidates.map((one, i) => ({ ...one, i, numeric: one.values.some((value) => value !== undefined && ["number", "time", "date"].includes(pickReads(value))) })).sort((a, b) => a.level - b.level || rank(a) - rank(b) || a.i - b.i);
  for (const one of sorted) {
    const names = one.names.map((name) => pickLabelName(pickWords(name))).filter((name) => name !== "_");
    let name = names.find((n) => !used.has(n)) || names[0] || "label";
    for (let i = 2, base = name; used.has(name); i++) name = base + "_" + i;
    used.add(name);
    const first = !chosen.has(one.level) && one.values.length > 1 && !/^\d{1,4}[:/-]\d/.test(one.value) && tells(one);
    if (first) chosen.add(one.level);
    labels.push({ id: one.level + " " + one.expression, level: one.level, expression: one.expression, name, chosen: first, value: one.value });
  }
  const more = labels.filter((label) => !label.chosen);
  return [...labels.filter((label) => label.chosen), ...more.slice(0, Math.max(0, pickLabelLimit - chosen.size))];
}

// pickValue is what a text gives a rule: the value as reads reads it,
// undefined for one that it does not.
function pickValue(text, reads) {
  if (reads === "text") return "1";
  const own = pickReads(text);
  if (own !== reads) return undefined;
  return reads === "number" ? pickNumeric(text) : String(Date.parse(text.trim().replace(",", ".")) / 1000);
}

// pickFlat is the rule of a source of texts, as pickRule answers one. made is
// its items, its expression, and entries, each the text there, or undefined,
// and of, which answers a label's value in it. A picked text is a label of a
// series of 1, by own, the expression that reads the text as a label, or,
// where there is none, a series that is 1 while the text is there. close is
// whether two series are alike but for the text, which may change. exact is
// whether a label keeps the blanks around its text, as a table's does.
function pickFlat(pick, reads, made) {
  const told = (text) => made.exact ? text : text.trim(), samples = [], seen = new Set(), bare = new Set(), text = reads === "text";
  let missing = 0, unread = 0, same = false, close = false;
  for (const entry of made.entries) {
    if (entry.text === undefined || entry.text.trim() === "") { missing++; continue; }
    let value = pickValue(entry.text, reads);
    if (value === undefined) { unread++; continue; }
    if (text && !made.own) value = entry.text.trim() === made.text ? "1" : "0";
    const labels = {};
    for (const label of pick.labels) {
      const at = entry.of(label);
      if (at !== undefined && told(at) !== "") labels[label.name] = told(at);
    }
    const others = JSON.stringify(Object.entries(labels).sort());
    if (bare.has(others)) close = true;
    bare.add(others);
    if (text && made.own) labels[made.own.name] = told(entry.text);
    const identity = JSON.stringify(Object.entries(labels).sort());
    if (seen.has(identity)) same = true;
    seen.add(identity);
    samples.push({ labels, value });
  }
  const lines = ["- name: " + pickYAML(pick.name)];
  if (pick.description !== "") lines.push("  description: " + pickYAML(pick.description));
  lines.push("  type: " + pick.type);
  if (made.items) lines.push("  items: " + pickYAML(made.items));
  lines.push("  expression: " + pickYAML(made.expression));
  if (reads === "time") lines.push("  time_format: rfc3339");
  if (reads === "date") lines.push('  time_format: "2006-01-02"');
  if (text) lines.push("  value_map:", ...(made.own ? ['    "*": 1'] : ["    " + JSON.stringify(made.text) + ": 1", '    "*": 0']));
  if (missing > 0) lines.push("  required: false");
  const labels = [...pick.labels, ...(text && made.own ? [made.own] : [])];
  if (labels.length > 0) lines.push("  labels:");
  for (const label of labels) lines.push("    - name: " + pickYAML(label.name), "      expression: " + pickYAML(label.expression));
  return { lines, items: made.items || "", value: made.expression, samples, missing, unread, same, close };
}

// pickNamed is a metric's name of words, the last most of them.
function pickNamed(keys, reads, counter, most = 3) {
  const words = [];
  for (const key of keys.map(pickWords).filter((key) => key !== "").slice(-most)) if (key !== words[words.length - 1]) words.push(key);
  let name = words.join("_") || "value";
  if (!/^[a-z_]/.test(name)) name = "_" + name;
  if (reads === "time" || reads === "date") return /_timestamp_seconds$/.test(name) ? name : name.replace(/_(timestamp|time|date|at)$/, "") + "_timestamp_seconds";
  if (reads === "text") return /_info$/.test(name) ? name : name + "_info";
  return counter && !/_total$/.test(name) ? name + "_total" : name;
}

// --- CSV and the rows of SQL ---

// pickTable is the source of a table. A csv rule reads its column in every
// row, so a path, a row and a column, has no level to choose.
function pickTable(columns, rows) {
  const all = columns.map((name, i) => ({ name, i })), titled = (i) => /^\d+$/.test(columns[i]) ? "column_" + columns[i] : columns[i];
  const label = ({ name, i }, row) => ({ level: 0, expression: name, names: [titled(i)], value: rows[row][i] ?? "", values: rows.map((one) => one[i]) });
  const source = {
    kind: "table", columns, rows,
    at: ([row, column]) => rows[row][column],
    levels: () => [],
    labels: ([row, column], every, text) => pickOffered(all.filter((one) => one.i !== column && pickNaming(one.name, rows[row][one.i] ?? "")).map((one) => label(one, row)), text ? [source.own([row, column]).name] : []),
    valueOf: (path, every, one) => one.value,
    own: ([, column]) => ({ name: pickLabelName(pickWords(titled(column)) || "value"), expression: columns[column] }),
    pattern: ([, column]) => [null, column],
    fits: pickFits,
    shown: ([, column]) => columns[column],
    name: ([, column], every, reads, counter) => pickNamed([titled(column)], reads, counter),
    counter: ([, column]) => /(^|_)total$/.test(pickWords(columns[column])),
    rule: (path, pick) => pickFlat(pick, pickReads(source.at(path)), {
      expression: columns[path[1]], own: source.own(path), exact: true,
      entries: rows.map((row) => ({ text: row[path[1]], of: (one) => row[columns.indexOf(one.expression)] })),
    }),
    read: (items, expression) => items === "" && columns.includes(expression) ? [null, columns.indexOf(expression)] : null,
  };
  return source;
}

// pickRows is the table of a sql collector's rows, a JSON list of objects, or
// null for a body that is none.
function pickRows(body) {
  let rows;
  try { rows = JSON.parse(body); } catch (error) { return null; }
  if (!Array.isArray(rows) || rows.length === 0 || !rows.every(pickObject)) return null;
  const columns = [...new Set(rows.flatMap(Object.keys))];
  const text = (value) => value === undefined || value === null ? "" : typeof value === "boolean" ? String(Number(value)) : typeof value === "object" ? JSON.stringify(value) : String(value);
  return pickTable(columns, rows.map((row) => columns.map((name) => text(row[name]))));
}

// --- XML and HTML ---

// pickDocument is the elements of a decoded document, each its name, its
// attributes, its elements, its nodes as they are shown, and where it is.
function pickDocument(markup) {
  const all = [], build = (nodes, parent) => {
    const counts = {};
    parent.nodes = nodes.map((node) => {
      if (typeof node === "string") return node;
      const [tag, attributes, inside] = node, element = { id: all.length, tag, attributes, parent, depth: parent.depth + 1, index: counts[tag] = (counts[tag] || 0) + 1 };
      all.push(element);
      build(inside, element);
      return element;
    });
    parent.kids = parent.nodes.filter((node) => typeof node !== "string");
  };
  const root = { id: -1, tag: "", attributes: [], parent: null, depth: -1, index: 1 };
  build(markup, root);
  root.all = all;
  return root;
}
const pickAttribute = (element, name) => { const own = element.attributes.find(([key]) => key === name); return own && own[1]; };
const pickTextOf = (element) => element.nodes.map((node) => typeof node === "string" ? node : pickTextOf(node)).join("");
// An element whose text is its own, no other's below it.
const pickOwnText = (element) => element.nodes.some((node) => typeof node === "string") && element.kids.every((kid) => pickTextOf(kid).trim() === "");
const pickChain = (element) => { const chain = []; for (let at = element; at.parent; at = at.parent) chain.unshift(at); return chain; };
const pickSiblings = (element) => element.parent.kids.filter((kid) => kid.tag === element.tag);

// pickXMLName is a name as an expression writes it, and pickSpaced a text as
// XPath's normalize-space has it, which leaves a no-break space as it is.
const pickXMLName = "[\\p{L}_][\\p{L}\\p{M}\\p{N}\u00b7_.-]*";
const pickSpaced = (text) => text.replace(/[ \t\r\n]+/g, " ").replace(/^ | $/g, "");

// pickXPath finds what an expression of the kind this file writes selects,
// each an element and the name of its attribute, or "", from the document or,
// with at, from one of them; null for an expression of more.
function pickXPath(root, expression, at) {
  let found = [at || { element: root, attribute: "" }], rest = expression;
  const name = pickXMLName + "(?::" + pickXMLName + ")?", predicate = "\\[(?:[^\\[\\]'\"]|'[^']*'|\"[^\"]*\"|\\[\\d+\\])*\\]";
  const step = new RegExp("^(//|/)?(?:(\\.\\.)|(\\.)(?![\\w.])|@(" + name + ")|(preceding-sibling::)?(\\*|" + name + ")((?:" + predicate + ")*))", "u");
  let first = true;
  while (rest !== "") {
    const own = step.exec(rest);
    if (!own || (first ? own[1] !== undefined && at !== undefined : own[1] === undefined) || (own[1] === "//" && !first)) return null;
    rest = rest.slice(own[0].length);
    first = false;
    if (own[2]) found = found.map((one) => ({ element: one.attribute ? one.element : one.element.parent, attribute: "" })).filter((one) => one.element);
    else if (own[4]) found = found.filter((one) => one.attribute === "" && pickAttribute(one.element, own[4]) !== undefined).map((one) => ({ element: one.element, attribute: own[4] }));
    else if (own[6]) {
      const tests = (own[7] || "").match(new RegExp(predicate, "g")) || [], groups = own[1] === "//" ? [root, ...root.all].map((one) => one.kids) : found.map((one) => one.attribute ? [] : own[5] ? one.element.parent.kids.slice(0, one.element.parent.kids.indexOf(one.element)).reverse() : one.element.kids);
      const out = [];
      for (const group of groups) {
        let kept = group.filter((kid) => own[6] === "*" || kid.tag === own[6] || (kid.tag.startsWith("*[") && kid.tag === own[6] + tests[0]));
        for (const test of tests) {
          const inner = test.slice(1, -1), part = /^(.*?)=(?:'([^']*)'|"([^"]*)")$/s.exec(inner), has = /^contains\(concat\(' ',\s*@class,\s*' '\),\s*' ([^' ]+) '\)$/.exec(inner);
          if (/^\d+$/.test(inner)) kept = kept.slice(Number(inner) - 1, Number(inner));
          else if (has) kept = kept.filter((kid) => (pickAttribute(kid, "class") || "").split(/\s+/).includes(has[1]));
          else if (part) {
            const wanted = part[2] ?? part[3], spaced = /^normalize-space\((.*)\)$/.exec(part[1]), path = spaced ? spaced[1] : part[1];
            if (path === "local-name()") continue;
            let failed = false;
            kept = kept.filter((kid) => {
              const inside = pickXPath(root, path, { element: kid, attribute: "" });
              if (inside === null) failed = true;
              else if (spaced) return inside.length > 0 && pickSpaced(pickXPathText(inside[0])) === wanted;
              return !failed && inside.some((one) => pickXPathText(one) === wanted);
            });
            if (failed) return null;
          } else return null;
        }
        out.push(...kept);
      }
      found = [...new Set(out)].map((element) => ({ element, attribute: "" }));
    }
  }
  return found;
}
const pickXPathText = (one) => one.attribute ? pickAttribute(one.element, one.attribute) : pickTextOf(one.element);
const pickQuoted = (text) => !text.includes("'") ? "'" + text + "'" : !text.includes('"') ? '"' + text + '"' : null;

// pickCSS finds the elements a selector of the kind this file writes selects
// below an element, or null for a selector of more.
function pickCSS(root, selector, below = root) {
  // A blank in an attribute's value parts nothing.
  const parts = selector.split(/( > | )(?=(?:[^"]*"[^"]*")*[^"]*$)/), tests = [];
  for (let i = 0; i < parts.length; i += 2) {
    const own = /^([a-z][\w-]*|\*)?((?:#[\w-]+|\.[\w-]+|\[[\w-]+="[^"\\]*"\]|:nth-of-type\(\d+\))*)$/i.exec(parts[i]);
    if (!own || parts[i] === "") return null;
    tests.push({ tag: own[1], direct: parts[i - 1] === " > ", more: own[2].match(/#[\w-]+|\.[\w-]+|\[[\w-]+="[^"]*"\]|:nth-of-type\(\d+\)/g) || [] });
  }
  const is = (element, test) => (!test.tag || test.tag === "*" || element.tag === test.tag) && test.more.every((more) => {
    if (more[0] === "#") return pickAttribute(element, "id") === more.slice(1);
    if (more[0] === ".") return (pickAttribute(element, "class") || "").split(/\s+/).includes(more.slice(1));
    const attribute = /^\[([\w-]+)="([^"]*)"\]$/.exec(more);
    return attribute ? pickAttribute(element, attribute[1]) === attribute[2] : element.index === Number(/\d+/.exec(more)[0]);
  });
  const matches = (element, i) => {
    if (!element.parent || !is(element, tests[i])) return false;
    if (i === 0) return true;
    if (tests[i].direct) return matches(element.parent, i - 1);
    for (let at = element.parent; at.parent; at = at.parent) if (matches(at, i - 1)) return true;
    return false;
  };
  const inside = (element) => { for (let at = element.parent; at; at = at.parent) if (at === below) return true; return false; };
  return root.all.filter((element) => inside(element) && matches(element, tests.length - 1));
}

// Words of a class that say how a thing is now, not which it is.
const pickState = /^(ok|up|down|on|off|good|bad|warn|warning|err|error|errors|fail|failed|failure|success|danger|critical|info|active|inactive|online|offline|healthy|unhealthy|degraded|red|green|yellow|orange|odd|even|selected|hidden|visible|open|closed)$/i;
const pickPlain = /^[A-Za-z_][\w-]*$/;
const pickClasses = (element) => (pickAttribute(element, "class") || "").split(/\s+/).filter((name) => pickPlain.test(name) && !pickState.test(name) && !/\d{3}/.test(name));
const pickCell = (element) => element.tag === "td" || element.tag === "th";
const pickGeneric = new Set(["html", "body", "div", "span", "p", "a", "b", "i", "em", "strong", "small", "td", "th", "tr", "tbody", "thead", "li", "ul", "ol", "code", "label", "dd", "dt", "dl"]);

// pickMarkup is the source of a document. A path is an element, by its number,
// and the attribute, or "" for the element's text. type is the transform,
// xpath or css, which reads no attribute; html is whether its names are
// HTML's, whose structure says less of what an element is than XML's does.
function pickMarkup(markup, html, type) {
  const root = pickDocument(markup), css = type === "css", cache = new Map();
  const attributeTold = (name) => html ? /^(id|name|title|alt|label|data-[\w.-]*)$/.test(name) : true;
  // Whether an expression can name an element: not HTML's o:p, whose colon
  // is no prefix's, nor, for css, one with other letters than a to z.
  const written = new RegExp("^" + (css ? "[a-z][\\w-]*" : html ? pickXMLName : pickXMLName + "(:" + pickXMLName + ")?|\\*\\[local-name\\(\\)='[^']*'\\]") + "$", css ? "i" : "u");
  const nameable = (element) => written.test(element.tag);
  // The elements below an element that are there as the ones of a chain are
  // below its like: a cell in the same column.
  const reaches = (from, chain, attribute) => {
    let at = [from];
    for (const step of chain) at = at.flatMap((one) => one.kids.filter((kid) => kid.tag === step.tag && (!html || !pickCell(step) || kid.index === step.index)));
    return attribute ? at.filter((one) => pickAttribute(one, attribute) !== undefined) : at.filter(pickOwnText);
  };
  // The siblings that hold more like the value picked, as the element does.
  const alike = (chain, d, attribute) => {
    const element = chain[d];
    if (html && (pickCell(element) || element.tag === "dd" || element.tag === "dt")) return [element];
    const own = html ? pickClasses(element)[0] : undefined, rest = chain.slice(d + 1);
    return pickSiblings(element).filter((one) => (own === undefined || pickClasses(one).includes(own)) && reaches(one, rest, attribute).length > 0);
  };
  const levels = ([id, attribute]) => {
    const chain = pickChain(root.all[id]), found = [];
    chain.forEach((element, d) => {
      if (css && d === chain.length - 1) return;
      const like = alike(chain, d, attribute);
      if (like.length < 2) return;
      const rest = chain.slice(d + 1), reads = pickReads(source.at([id, attribute]));
      const kinds = like.map((one) => pickReads(textAt(reaches(one, rest, attribute)[0], attribute)));
      // A row whose first cell says what the next one is, is of its own.
      const own = chain[chain.length - 1], apart = html && element.tag === "tr" && pickCell(own) && headerOf(own) === "" && pickSiblings(own).length + own.index < 4;
      const every = !apart && (rest.length > 0 || !html || element.tag === "li" || attribute !== "") && kinds.every((kind) => kind === reads || kind === "");
      found.push({ at: d, map: false, count: like.length, every, index: like.indexOf(element) });
    });
    return found;
  };
  const textAt = (element, attribute) => attribute ? pickAttribute(element, attribute) : pickTextOf(element);
  // One child of an element, told from its siblings by what it is, if it can
  // be, and by its place otherwise.
  const only = (element) => {
    const siblings = pickSiblings(element), unlike = (value) => siblings.filter((one) => value(one) === value(element)).length === 1;
    if (siblings.length === 1) return element.tag;
    if (!(html && pickCell(element))) {
      const keys = element.attributes.map(([key]) => key).filter((key) => key === "id" || (attributeTold(key) && pickRank(key) < pickIdentity.length)).sort((a, b) => pickRank(a) - pickRank(b));
      for (const key of keys) {
        const value = pickAttribute(element, key);
        if (value === "" || !unlike((one) => pickAttribute(one, key))) continue;
        if (!css && pickQuoted(value)) return element.tag + "[@" + key + "=" + pickQuoted(value) + "]";
        if (css && pickPlain.test(key) && /^[^"\\\n\r\f]*$/.test(value)) return element.tag + "[" + key + '="' + value + '"]';
      }
      const own = pickClasses(element).find((name) => siblings.filter((one) => pickClasses(one).includes(name)).length === 1);
      if (html && own) return element.tag + (css ? "." + own : byClass(element, own));
      if (!css) {
        const named = names(element).find((one) => one.path !== "" && unlike((other) => textThere(other, one.path)));
        if (named) return element.tag + "[normalize-space(" + named.path + ")=" + pickQuoted(named.value) + "]";
      }
    }
    return element.tag + (css ? ":nth-of-type(" + element.index + ")" : "[" + element.index + "]");
  };
  const byClass = (element, name) => pickAttribute(element, "class") === name ? "[@class='" + name + "']" : "[contains(concat(' ', @class, ' '), ' " + name + " ')]";
  const textThere = (element, path) => { const found = pickXPath(root, path, { element, attribute: "" }); return found && found[0] ? pickSpaced(pickXPathText(found[0])) : undefined; };
  // The texts straight below an element that name it: not a number or a time.
  const names = (element) => {
    const kids = element.kids.filter((kid) => pickOwnText(kid) && (html ? pickCell(kid) || kid.tag === "dt" : pickSiblings(kid).length === 1 && pickRank(kid.tag) < pickIdentity.length));
    return kids.map((kid) => ({ kid, path: pickSiblings(kid).length === 1 ? kid.tag : kid.tag + "[" + kid.index + "]", value: pickSpaced(pickTextOf(kid)) }))
      .filter((one) => one.value !== "" && one.value.length <= 64 && pickReads(one.value) === "text" && pickQuoted(one.value)).slice(0, 3);
  };
  // The header of a cell's column, and what names its row.
  const headerOf = (cell) => {
    let table = cell;
    while (table && table.tag !== "table") table = table.parent;
    const place = cell.parent.kids.filter(pickCell).indexOf(cell);
    const rows = table ? root.all.filter((one) => one.tag === "tr" && pickChain(one).includes(table)) : [];
    const head = rows.find((row) => row !== cell.parent && row.kids.filter(pickCell).length > place && row.kids.filter(pickCell).every((kid) => kid.tag === "th"));
    return head ? pickTextOf(head.kids.filter(pickCell)[place]).trim() : "";
  };
  const termOf = (element) => {
    const before = element.parent.kids.slice(0, element.parent.kids.indexOf(element)).reverse().find((kid) => kid.tag === "dt");
    return element.tag === "dd" && before ? pickTextOf(before).trim() : "";
  };
  const stepOf = (chain, d, attribute, level) => {
    const element = chain[d], siblings = pickSiblings(element);
    if (!level || !level.every) {
      const term = html && !css ? termOf(element) : "";
      if (term !== "" && pickQuoted(term) && siblings.filter((one) => termOf(one) === term).length === 1) {
        const text = pickTextOf(element.parent.kids[element.parent.kids.indexOf(element) - 1]), spaced = pickSpaced(text);
        return "dd[" + (text === spaced ? "preceding-sibling::dt[1]" : "normalize-space(preceding-sibling::dt[1])") + "=" + pickQuoted(spaced) + "]";
      }
      return only(element);
    }
    const like = alike(chain, d, attribute), own = html ? pickClasses(element)[0] : undefined;
    return element.tag + (own !== undefined && like.length < siblings.length ? css ? "." + own : byClass(element, own) : "");
  };
  // An element that the whole document has once, or, for a level, that no
  // other than its entries is like: where a path can start.
  const anchorOf = (element, like) => {
    const same = (test) => root.all.filter(test).length === like.length && like.every(test), id = pickAttribute(element, "id"), own = pickClasses(element)[0];
    if (like.length === 1 && id !== undefined && pickPlain.test(id) && !/\d{4}/.test(id) && same((one) => pickAttribute(one, "id") === id)) return css ? "#" + id : "//" + element.tag + "[@id='" + id + "']";
    if (own !== undefined && same((one) => one.tag === element.tag && pickClasses(one).includes(own))) return css ? element.tag + "." + own : "//" + element.tag + byClass(element, own);
    if (!pickGeneric.has(element.tag) && same((one) => one.tag === element.tag)) return css ? element.tag : "//" + element.tag;
    return "";
  };
  const chainTo = (chain, to, every, attribute) => {
    const steps = chain.slice(0, to + 1).map((element, d) => stepOf(chain, d, attribute, every.find((level) => level.at === d))), first = every.length > 0 ? every[0].at : chain.length;
    if (html) for (let d = Math.min(to, first); d >= 0; d--) {
      const anchor = anchorOf(chain[d], d === first ? alike(chain, d, attribute) : [chain[d]]);
      if (anchor !== "") return [anchor, ...steps.slice(d + 1)].join(css ? " > " : "/");
    }
    return css ? steps.join(" > ") : "/" + steps.join("/");
  };
  // The steps from an element down to one below it, as a rule reads one of
  // its labels.
  const below = (from, to) => pickChain(to).slice(from.depth + 1).map(only).join(css ? " > " : "/");
  // For css the elements that items selects, and the value within one.
  const made = (path, every) => {
    const [id, attribute] = path, chain = pickChain(root.all[id]), last = every.length > 0 ? every[every.length - 1].at : -1;
    if (!css) return { items: "", expression: chainTo(chain, chain.length - 1, every, attribute) + (attribute ? "/@" + attribute : ""), last };
    if (last < 0) return { items: "", expression: chainTo(chain, chain.length - 1, every, attribute), last };
    return { items: chainTo(chain, last, every, attribute), expression: below(chain[last], chain[chain.length - 1]), last };
  };
  const selected = (pattern) => {
    const key = pattern.join("\n");
    if (!cache.has(key)) {
      if (cache.size > 200) cache.clear();
      const [items, expression] = pattern;
      const elements = css ? (items === "" ? pickCSS(root, expression) : (pickCSS(root, items) || []).flatMap((item) => pickCSS(root, expression, item) || [])) : null;
      const found = css ? elements && elements.map((element) => ({ element, attribute: "" })) : pickXPath(root, expression);
      cache.set(key, new Set((found || []).map((one) => one.element.id + " " + one.attribute)));
    }
    return cache.get(key);
  };
  // The words in front of an element in its parent's text: Total: <b>5</b>.
  const before = (element) => {
    const at = element.parent.nodes[element.parent.nodes.indexOf(element) - 1];
    return typeof at === "string" && /[A-Za-z]/.test(at) ? (at.trim().match(/[^\s:=]+/g) || []).slice(-3).join(" ") : "";
  };
  const wordsOf = (element, own) => {
    const id = pickAttribute(element, "id"), inside = pickClasses(element)[0];
    if (!html) return element.tag.replace(/^.*:|^\*\[local-name\(\)='|'\]$/g, "");
    if (own && pickCell(element)) return headerOf(element) || (element.kids.length === 0 && names(element.parent)[0] && names(element.parent)[0].kid !== element ? names(element.parent)[0].value : "");
    if (own && element.tag === "dd") return termOf(element);
    return id !== undefined && !/\d{3}/.test(id) ? id : inside !== undefined ? inside : pickGeneric.has(element.tag) || pickCell(element) || /^(table|section|main|article|header|footer)$/.test(element.tag) ? (own ? before(element) : "") : element.tag;
  };
  const keysOf = ([id, attribute], every) => {
    const chain = pickChain(root.all[id]), last = chain.length - 1;
    const keys = chain.map((element, d) => {
      const words = wordsOf(element, d === last), level = every.find((one) => one.at === d);
      return level || every.some((one) => one.at > d && chain.slice(d + 1, one.at).every((between) => wordsOf(between, false) === "") && wordsOf(chain[one.at], false) === "") ? pickSingular(pickWords(words)) : words;
    });
    // The document's own name says little beside those below it.
    const told = keys.filter((key) => key !== "");
    if (!html && told.length > 1) told.shift();
    return [...told, ...(attribute && !(attribute === "value" && told.length > 0) ? [attribute.replace(/^data-|^.*:/, "")] : [])];
  };
  const source = {
    kind: "markup", root, html,
    at: ([id, attribute]) => textAt(root.all[id], attribute).trim(),
    // What is shown to pick: an attribute of HTML mostly says how a page looks.
    offers: (element, attribute) => pickChain(element).every(nameable) && (attribute === "" ? !(html && /^(h[1-6]|title|dt|th|label)$/.test(element.tag)) && pickOwnText(element) && pickReads(pickTextOf(element)) !== ""
      : !css && pickReads(pickAttribute(element, attribute)) !== "" && (!html || /^(value|datetime|content|data-[\w.-]*)$/.test(attribute))),
    levels,
    labels: (path, every, text) => {
      const [id, attribute] = path, chain = pickChain(root.all[id]), target = chain[chain.length - 1], { last } = made(path, every), candidates = [];
      every.forEach((level, i) => {
        // A css rule reads its labels within the item, the innermost.
        if (css && level.at !== last) return;
        const element = chain[level.at], up = css ? "" : "../".repeat(target.depth - element.depth + (attribute ? 1 : 0)), like = alike(chain, level.at, attribute);
        const add = (path, named, value) => {
          const read = (one) => css ? (pickCSS(root, path, one) || []).map(pickTextOf)[0] : textThere(one, path);
          candidates.push({ level: i, expression: up + path, word: pickWords(named[named.length - 1]) === "name" ? "name" : named[0], names: named, value: pickSpaced(value), values: like.map(read).map((text) => text && text.trim()) });
        };
        const entry = wordsOf(element, false);
        const named = (word) => ["name", "key", "title", "text"].includes(pickWords(word)) && entry !== "" ? [entry, word] : [word, entry + "_" + word];
        if (!css) for (const [key, value] of element.attributes) if (attributeTold(key) && !(element === target && key === attribute) && pickNaming(key, value)) add("@" + key, named(key.replace(/^data-/, "")), value);
        // What repeats below the level is no name of its entries.
        const deeper = source.levels(path).filter((one) => one.at > level.at).flatMap((one) => pickSiblings(chain[one.at]));
        const walk = (at, depth) => {
          for (const kid of at.kids) {
            if (deeper.includes(kid) || kid.tag === "thead" || !nameable(kid)) continue;
            if (kid !== target && pickOwnText(kid)) {
              const value = pickTextOf(kid).trim(), word = wordsOf(kid, true) || (pickCell(kid) && pickReads(pickTextOf(kid)) !== "text" ? "column_" + kid.index : "name"), path = below(element, kid);
              if (pickNaming(word, value) && !(css && pickCSS(root, path, element).length !== 1)) add(path, named(word), value);
            }
            if (!css && !html && kid !== target) for (const [key, value] of kid.attributes) if (pickNaming(key, value)) add(below(element, kid) + "/@" + key, [wordsOf(kid, false) + "_" + key], value);
            if (depth < 3 && candidates.length < 40) walk(kid, depth + 1);
          }
        };
        walk(element, 1);
      });
      return pickOffered(candidates, text && source.own(path, every) ? [source.own(path, every).name] : []);
    },
    valueOf: (path, every, one) => one.value,
    own: (path, every) => {
      const keys = keysOf(path, []), name = pickLabelName(pickWords(keys[keys.length - 1] || "") || "value");
      const { items, expression } = made(path, every);
      return css && items === "" ? null : { name, expression: css ? expression : "." };
    },
    pattern: (path, every) => { const { items, expression } = made(path, every); return [items, expression]; },
    fits: (pattern, [id, attribute]) => selected(pattern).has(id + " " + attribute),
    shown: (path, every) => { const { items, expression } = made(path, every); return (items === "" ? "" : items + " › ") + expression; },
    title: ([id], level) => {
      const element = pickChain(root.all[id])[level.at], what = element.tag === "tr" ? "row" : element.tag.replace(/^\*\[local-name\(\)='|'\]$/g, "");
      const named = [...names(element).map((one) => one.value), pickAttribute(element, "name"), pickAttribute(element, "id")].find((value) => value !== undefined && value !== "" && value.length <= 32);
      return { title: "Series of <" + element.parent.tag + ">", every: "Every " + what + " (" + level.count + ")", only: "Only " + what + " " + (named || level.index + 1) };
    },
    name: (path, every, reads, counter, most = 3) => {
      const keys = keysOf(path, every);
      if (reads === "text" && !source.own(path, every)) return pickNamed([...keys, source.at(path)], "number", false, most);
      return pickNamed(keys, reads, counter, html && most === 3 ? 2 : most);
    },
    counter: (path, every) => /(^|_)total$/.test(pickWords(keysOf(path, every).pop() || "")),
    rule: (path, pick) => {
      const { items, expression } = made(path, pick.every), reads = pickReads(source.at(path)), read = (one) => pickXPathText(one).trim();
      let entries;
      if (!css) entries = pickXPath(root, expression).map((one) => ({ text: read(one), of: (label) => { const at = pickXPath(root, label.expression, one); return at && at[0] ? read(at[0]) : undefined; } }));
      else {
        const within = (item) => (selector) => { const at = pickCSS(root, selector, item)[0]; return at && pickTextOf(at).trim(); };
        entries = (items === "" ? [root] : pickCSS(root, items)).map((item) => ({ text: within(item)(expression), of: (label) => within(item)(label.expression) }));
      }
      return pickFlat(pick, reads, { items, expression, own: source.own(path, pick.every), text: source.at(path), entries });
    },
    read: (items, expression) => (css ? pickCSS(root, expression) : items === "" ? pickXPath(root, expression) : null) === null ? null : [items, expression],
  };
  return source;
}

// --- plain text ---

const pickPlaces = /[^\s]+/g;
// pickText is the source of plain text. A path is a line and where in it the
// value starts. The pattern written matches a whole line up to its value:
// every line alike, or, for the value picked alone, what stands before it.
function pickText(body) {
  const lines = body.split("\n").map((line) => line.replace(/\r$/, ""));
  // A line's words, each where it starts and its parts: what is before the
  // value in it (cpu=, "), the value, and what follows it (%, ms, a comma).
  const partsOf = (line) => [...line.matchAll(pickPlaces)].map((word) => {
    const own = /^((?:[\w.:/-]*[=:])?["'([{<]*)(.*?)(["')\]}>,;:]*)$/s.exec(word[0]);
    let [, before, core, after] = own;
    // A time, a date, an address or a version is no number of its parts.
    if (/^["'([{<]*v?\d+([:.\/-]\d+){2,}|^["'([{<]*\d+[:\/-]\d+/.test(word[0])) return { start: word.index, word: word[0], before: "", core: word[0], after: "", number: false };
    const number = /^([$€£]?)([+-]?(?:\d+\.?\d*|\.\d+)(?:e[+-]?\d+)?)(%|[a-zA-Zµ°/]{0,8})$/i.exec(core);
    if (number && !(number[3] === "" ? false : /^\d+$/.test(number[2]) && /^[a-z]$/i.test(number[3]) && !/[smhdbkgt%cf]/i.test(number[3]))) return { start: word.index, word: word[0], before: before + number[1], core: number[2], after: number[3] + after, number: true };
    if (core === "") [before, core] = ["", before];
    return { start: word.index, word: word[0], before, core, after, number: false };
  });
  const words = lines.map((line) => line.length > 4000 ? [] : partsOf(line));
  const place = ([line, start]) => words[line].findIndex((word) => word.start + word.before.length === start);
  // A word that says what the one before it asks: status: ok, state=up.
  const told = (line, i) => {
    const word = words[line][i];
    return word.core !== "" && /[A-Za-z]/.test(word.core) && (/[=:]["']?$/.test(word.before) || (i > 0 && words[line].length <= 4 && /[:=]$/.test(words[line][i - 1].word)));
  };
  const escape = (text) => text.replace(/[\\^$.*+?()[\]{}|/]/g, (c) => c === "/" ? c : "\\" + c);
  // The page parts words at every blank there is, a no-break space too, which
  // \S of the exporter's patterns takes for a letter: a pattern of a text with
  // such blanks names them.
  const wide = [...new Set(body.match(/[^\S \t\r\n]/g) || [])].map((c) => ({ "\f": "\\f", "\v": "\\v" })[c] || c).join("");
  const blanks = (pattern) => wide === "" ? pattern : pattern.replace(/\[ \\t(\\r)?\]|\\[\s\S]/g, (part) => part[0] === "[" ? part.slice(0, -1) + wide + "]" : part === "\\S" ? "[^\\s" + wide + "]" : part === "\\s" ? "[\\s" + wide + "]" : part);
  // The names of the columns: a first line of words over lines as wide.
  const headerFor = (line) => {
    for (let i = line - 1; i >= 0 && words[i].length > 0; i--) if (words[i].length === words[line].length && words[i].every((word) => !word.number && word.before === "")) return i;
    return -1;
  };
  // The word over a value: that of a header, or, over a line of numbers, of
  // a line of one word more, which starts with what they are of.
  const over = (line, i) => {
    const header = headerFor(line);
    if (header >= 0) return words[header][i].word;
    const above = line > 0 ? words[line - 1] : [];
    return words[line].length > 1 && above.length === words[line].length + 1 && words[line].every((word) => word.number) && above.every((word) => /^[A-Za-z_-]+:?$/.test(word.word)) ? above[i + 1].word : "";
  };
  // The lines like the one picked: as many words, with the same before and
  // after the value, and the same names before each =.
  const alikeCache = new Map();
  const shape = (word) => /[=:]["']?$/.test(word.before) ? word.before : "";
  const alike = (path) => {
    const key = path.join(" ");
    if (alikeCache.has(key)) return alikeCache.get(key);
    const [line] = path, i = place(path), own = words[line], value = own[i];
    const found = lines.map((_, at) => at).filter((at) => words[at].length === own.length && words[at].every((word, j) => shape(word) === shape(own[j]) && (j === i || word.number === own[j].number)) && words[at][i].before === value.before && (words[at][i].number ? !value.number || words[at][i].after === value.after : !value.number && words[at][i].core !== "") && at !== headerFor(line));
    if (alikeCache.size > 500) alikeCache.clear();
    alikeCache.set(key, found);
    return found;
  };
  const labelled = (path) => {
    const [line] = path, i = place(path), like = alike(path), header = headerFor(line), used = new Set(["value"]);
    return words[line].map((word, j) => {
      if (j === i) return null;
      const all = like.map((at) => words[at][j]), fixed = all.every((one) => one.word === word.word);
      const after = all.every((one) => one.after === word.after) ? word.after : "", before = all.every((one) => one.before === word.before) ? word.before : "";
      const own = before.replace(/[=:"'([{<]+$/, "").split(/[.:/]/).pop();
      // "Room: kitchen" names its text by the word before.
      const said = j > 0 && /^[A-Za-z][\w-]*[:=]$/.test(words[line][j - 1].word) && like.every((at) => words[at][j - 1].word === words[line][j - 1].word) ? words[line][j - 1].word : "";
      let name = pickWords(header >= 0 ? words[header][j].word : own) || pickWords(said) || (j === 0 ? "name" : "word_" + (j + 1));
      name = pickLabelName(name);
      for (let n = 2, base = name; used.has(name); n++) name = base + "_" + n;
      used.add(name);
      const textOf = (one) => one.word.slice(before.length, after === "" ? undefined : one.word.length - after.length);
      return { j, name, fixed, before, after, textOf, value: textOf(word), values: all.map(textOf) };
    });
  };
  const NUMBER = "[-+]?[0-9.]+", EXPONENT = "[-+]?[0-9.]+(?:[eE][-+]?[0-9]+)?";
  const valuePart = (path, like) => {
    const [line] = path, i = place(path), value = words[line][i], number = value.number;
    const after = like.every((at) => words[at][i].after === value.after) ? value.after : null;
    const group = !number ? (after ? "\\S+?" : "\\S+") : like.some((at) => /e/i.test(words[at][i].core)) ? EXPONENT : NUMBER;
    return escape(value.before) + "(?P<value>" + group + ")" + (after === null ? "\\S*" : escape(after));
  };
  // The pattern of every line alike, with a group for each of the labels.
  const everyPattern = (path, groups) => {
    const labels = labelled(path), i = place(path), like = alike(path);
    return blanks("(?m)^[ \\t]*" + words[path[0]].map((word, j) => {
      if (j === i) return valuePart(path, like);
      const own = labels[j];
      if (own.fixed && !groups.includes(own.name)) return escape(word.word);
      return groups.includes(own.name) ? escape(own.before) + "(?P<" + own.name + ">\\S" + (own.after === "" ? "+" : "+?") + ")" + escape(own.after) : own.before === "" ? "\\S+" : escape(own.before) + "\\S*";
    }).join("[ \\t]+") + "[ \\t\\r]*$");
  };
  const matches = (pattern) => {
    let re;
    try { re = new RegExp(pattern.replace(/^\(\?m\)/, "").replaceAll("(?P<", "(?<"), /^\(\?m\)/.test(pattern) ? "gdm" : "gd"); } catch (error) { return null; }
    const found = [], starts = [];
    let at = 0;
    for (const line of body.split("\n")) { starts.push(at); at += line.length + 1; }
    for (const match of body.matchAll(re)) {
      const [start] = match.indices.groups && match.indices.groups.value || match.indices[1] || match.indices[0];
      let line = 0, high = starts.length - 1;
      while (line < high) { const middle = Math.ceil((line + high) / 2); if (starts[middle] <= start) line = middle; else high = middle - 1; }
      found.push({ line, start: start - starts[line], groups: match.groups || {}, text: match.groups && match.groups.value !== undefined ? match.groups.value : match[1] ?? match[0] });
    }
    return found;
  };
  // The pattern of the value picked alone: the words before it in its line,
  // whose numbers may change, as they tell it from any other, or else the
  // line above it too, or the number of its line.
  const onlyCache = new Map();
  const onlyPattern = (path) => {
    const key = path.join(" ");
    if (onlyCache.has(key)) return onlyCache.get(key);
    const [line] = path, i = place(path), value = valuePart(path, [line]);
    const loose = (word) => word.number || /\d/.test(word.core) ? (word.number ? escape(word.before) + "\\S+" : "\\S+") : escape(word.word);
    const joined = (list) => list.map(loose).join("[ \\t]+") + (list.length > 0 ? "[ \\t]+" : "");
    const before = words[line].slice(0, i), tries = [];
    const telling = before.some((word) => !word.number && /[A-Za-z]/.test(word.core)) || /[A-Za-z]/.test(words[line][i].before);
    if (telling) {
      // The nearest words are enough where they are there once.
      const near = before.findLastIndex((word) => !word.number && /[A-Za-z]/.test(word.core));
      if (/[A-Za-z]/.test(words[line][i].before)) tries.push("(?:^|\\s)" + value);
      if (near > 0) tries.push("(?:^|\\s)" + joined(before.slice(near)) + value);
      tries.push("(?m)^[ \\t]*" + joined(before) + value);
    }
    if (line > 0 && words[line - 1].length > 0 && /[A-Za-z]/.test(lines[line - 1])) tries.push("(?m)^[ \\t]*" + words[line - 1].map(loose).join("[ \\t]+") + "[ \\t\\r]*\\n[ \\t]*" + joined(before) + value);
    tries.push("^(?:[^\\n]*\\n){" + line + "}[ \\t]*" + before.map(() => "\\S+[ \\t]+").join("") + value);
    tries.forEach((pattern, at) => { tries[at] = blanks(pattern); });
    const found = tries.find((pattern) => { const all = matches(pattern); return all !== null && all.length === 1 && all[0].line === line && all[0].start === path[1] && all[0].text === words[line][i].core; }) || tries[tries.length - 1];
    if (onlyCache.size > 500) onlyCache.clear();
    onlyCache.set(key, found);
    return found;
  };
  const made = (path, every, labels = []) => every.length > 0 ? everyPattern(path, labels.map((label) => label.expression)) : onlyPattern(path);
  const cache = new Map();
  const keysOf = (path, every) => {
    const word = words[path[0]][place(path)], keys = sayingOf(path, every), own = UNITS[(/^[a-zA-Z°%]+/.exec(word.after) || [""])[0]];
    return word.number && own && !pickWords(keys.join("_")).includes(own) ? [...keys.slice(0, -1), (keys[keys.length - 1] || "") + "_" + own] : keys;
  };
  const UNITS = { "%": "percent", ms: "milliseconds", s: "seconds", "°C": "celsius", C: "celsius", B: "bytes" };
  const sayingOf = (path, every) => {
    const [line] = path, i = place(path), header = headerFor(line), word = words[line][i], own = word.before.replace(/[=:"'([{<]+$/, "").split("/").pop();
    if (own !== "") return [own];
    if (header >= 0) return [...(every.length > 0 ? [] : words[line].slice(0, 1).filter((one) => !one.number).map((one) => one.core)), words[header][i].word];
    if (over(line, i) !== "") return [over(line, i)];
    // The words since the number before it, or all of them.
    const last = words[line].slice(0, i).findLastIndex((one) => one.number), said = (list) => list.filter((one) => !one.number && /[A-Za-z]/.test(one.core) && !(every.length > 0 && labelled(path)[words[line].indexOf(one)].fixed === false) && !/^(of|is|in|at|to|the|and|a|was|are|with|by|for)$/i.test(one.core));
    const near = said(words[line].slice(last + 1, i)), before = near.length > 0 ? near : said(words[line].slice(0, i));
    const unit = words[line].slice(i + 1).filter((one) => !one.number && /^[A-Za-z]+[,;]?$/.test(one.word));
    return before.length > 0 ? before.slice(-3).map((one) => one.core) : unit.slice(0, 2).map((one) => UNITS[one.core] || one.core);
  };
  const source = {
    kind: "text", lines, words, told,
    at: (path) => words[path[0]][place(path)].core,
    offers: (line, i) => words[line][i].number || told(line, i),
    levels: (path) => {
      const like = alike(path);
      if (like.length < 2) return [];
      const own = words[path[0]], named = own.some((word, j) => like.every((at) => words[at][j].word === word.word && /[A-Za-z]/.test(word.word))) || own.some((word) => shape(word) !== "");
      return [{ at: 0, map: false, count: like.length, every: headerFor(path[0]) >= 0 || own.length > 2 || named }];
    },
    labels: (path, every, text) => every.length === 0 ? [] : pickOffered(labelled(path).filter((one) => one && !one.fixed && pickNaming(one.name, one.value)).map((one) => ({ level: 0, expression: one.name, names: [one.name], value: one.value, values: one.values })), text ? ["value"] : []),
    valueOf: (path, every, one) => one.value,
    pattern: (path, every) => [made(path, every)],
    fits: ([pattern], [line, start]) => {
      if (!cache.has(pattern)) {
        if (cache.size > 200) cache.clear();
        cache.set(pattern, new Set((matches(pattern) || []).map((one) => one.line + " " + one.start)));
      }
      return cache.get(pattern).has(line + " " + start);
    },
    shown: (path, every) => every.length > 0 ? "every line like " + (path[0] + 1) : "line " + (path[0] + 1),
    title: (path, level) => ({ title: "Series of the text", every: "Every line alike (" + level.count + ")", only: "Only line " + (path[0] + 1) }),
    name: (path, every, reads, counter, most = 3) => pickNamed(keysOf(path, every), reads, counter, most),
    counter: (path, every) => /(^|_)total$/.test(pickWords(keysOf(path, every).pop() || "")),
    rule: (path, pick) => {
      const expression = made(path, pick.every, pick.labels), reads = pickReads(source.at(path)), keys = keysOf(path, pick.every);
      const own = { name: pickLabelName(pickWords(keys[keys.length - 1] || "") || "value"), expression: "value" };
      for (let n = 2, base = own.name; pick.labels.some((label) => label.name === own.name); n++) own.name = base + "_" + n;
      return pickFlat(pick, reads, { expression, own, entries: matches(expression).map((one) => ({ text: one.text, of: (label) => one.groups[label.expression] })) });
    },
    read: (items, expression) => items === "" && matches(expression) !== null ? [expression] : null,
  };
  return source;
}

// --- which format a pasted answer is ---

// The formats an answer can be shown as: its decoder and the transform whose
// rules read it, as they are written in the collector.
const pickFormats = {
  json: { name: "JSON", decoder: "json", transform: "jq" },
  yaml: { name: "YAML", decoder: "yaml", transform: "jq" },
  ndjson: { name: "NDJSON", decoder: "ndjson", transform: "jq" },
  csv: { name: "CSV", decoder: "csv", transform: "csv" },
  xml: { name: "XML", decoder: "xml", transform: "xpath" },
  html: { name: "HTML", decoder: "html", transform: "xpath" },
  "html-css": { name: "HTML, with CSS selectors", decoder: "html", transform: "css" },
  text: { name: "Text", decoder: "text", transform: "regex" },
  logfmt: { name: "logfmt", decoder: "logfmt", transform: "jq" },
  ini: { name: "INI", decoder: "ini", transform: "jq" },
  toml: { name: "TOML", decoder: "toml", transform: "jq" },
  sse: { name: "Server-sent events", decoder: "sse", transform: "jq" },
  prometheus: { name: "Prometheus text", decoder: "prometheus", transform: "prometheus" },
};

// pickExamples is the playground's example answer in each format but JSON:
// choosing a format while the example is there shows it in that format.
const pickExamples = {
  yaml: "rooms:\n  - name: kitchen\n    celsius: 21.5\n  - name: attic\n    celsius: 17\n",
  ndjson: '{"room": "kitchen", "celsius": 21.5}\n{"room": "attic", "celsius": 17}\n',
  csv: "room,floor,celsius\nkitchen,1,21.5\nattic,3,17\n",
  xml: '<rooms>\n  <room name="kitchen"><celsius>21.5</celsius></room>\n  <room name="attic"><celsius>17</celsius></room>\n</rooms>\n',
  html: '<table id="rooms">\n<tr><th>Room</th><th>Celsius</th></tr>\n<tr class="room"><td class="name">kitchen</td><td class="celsius">21.5</td></tr>\n<tr class="room"><td class="name">attic</td><td class="celsius">17</td></tr>\n</table>\n',
  text: "Rooms measured: 2\nRoom: kitchen, celsius: 21.5\nRoom: attic, celsius: 17\n",
  logfmt: "room=kitchen celsius=21.5\nroom=attic celsius=17\n",
  ini: "[kitchen]\ncelsius = 21.5\n\n[attic]\ncelsius = 17\n",
  toml: '[[rooms]]\nname = "kitchen"\ncelsius = 21.5\n\n[[rooms]]\nname = "attic"\ncelsius = 17\n',
  sse: 'data: {"room": "kitchen", "celsius": 21.5}\n\ndata: {"room": "attic", "celsius": 17}\n\n',
  prometheus: '# TYPE room_temperature_celsius gauge\nroom_temperature_celsius{room="kitchen"} 21.5\nroom_temperature_celsius{room="attic"} 17\n',
};
pickExamples["html-css"] = pickExamples.html;

// pickRecords splits CSV into its rows, each its cells and where it starts,
// without the blank ones. A quoted cell may hold line breaks.
function pickRecords(text, delimiter) {
  const rows = [];
  let cells = [], cell = "", quoted = false, start = 0;
  for (let i = 0; i <= text.length; i++) {
    if (i === text.length || (text[i] === "\n" && !quoted)) {
      cells.push(cell.replace(/\r$/, ""));
      if (text.slice(start, i).trim() !== "") rows.push({ cells, start });
      cells = []; cell = ""; start = i + 1;
    } else if (quoted && text[i] === '"' && text[i + 1] === '"') { cell += '"'; i++; }
    else if (text[i] === '"' && (quoted || cell === "")) quoted = !quoted;
    else if (text[i] === delimiter && !quoted) { cells.push(cell); cell = ""; }
    else cell += text[i];
  }
  return rows;
}

// pickDetect is the format that body looks to be in, one of pickFormats or
// "prometheus", and for CSV its delimiter and whether it has a header. YAML is
// a guess: what is none is text (pickDetect(body, true)).
function pickDetect(body, noYAML = false) {
  const text = body.trim(), lines = text.split(/\r?\n/).filter((line) => line.trim() !== "");
  const json = (one) => { try { const value = JSON.parse(one); return value !== null && typeof value === "object"; } catch (error) { return false; } };
  if (text === "") return { format: "json" };
  if (json(text)) return { format: "json" };
  if (lines.length > 1 && lines.every(json)) return { format: "ndjson" };
  if (/^<(\?xml|[A-Za-z_!])/.test(text)) return { format: /^<\?xml/.test(text) || !/^(<!--[\s\S]*?-->\s*)*(<!doctype html|<(html|head|body|div|table|ul|ol|dl|p|span|main|section|h[1-6]|pre)\b)/i.test(text) ? "xml" : "html" };
  if (lines.some((line) => /^# (TYPE|HELP) \S/.test(line)) || (lines.length > 0 && lines.every((line) => /^(#.*|[A-Za-z_:][\w:]*\{[^}]*\} [-+\d.eInfNa]+( \d+)?)$/.test(line)))) return { format: "prometheus" };
  if (lines.every((line) => /^(data|event|id|retry)?:/.test(line)) && lines.some((line) => /^data:/.test(line))) return { format: "sse" };
  if (lines.length > 1) for (const delimiter of ["\t", ";", ",", "|"]) {
    const records = pickRecords(text, delimiter), rows = records.map((record) => record.cells), count = rows[0].length, numeric = (row) => row.some((cell) => pickNumber.test(cell));
    if (count > 1 && rows.length > 1 && !records.some((record) => /^\s*[-#]/.test(text.slice(record.start, record.start + 200))) && rows.every((row) => row.length === count) && rows.slice(1).some(numeric) && (count > 2 || !rows[0].some((cell) => /[:=]/.test(cell)))) return { format: "csv", delimiter, header: !numeric(rows[0]) };
  }
  const pairs = /^\s*([\w.@/-]+=("(?:[^"\\]|\\.)*"|\S*)\s*)+$/;
  if (lines.every((line) => pairs.test(line)) && lines.some((line) => (line.match(/[\w.@/-]+=/g) || []).length > 1)) return { format: "logfmt" };
  if (lines.every((line) => /^\s*([#;].*|\[[^\]]+\]+\s*|[^=\s[{][^=]*=.*)$/.test(line)) && lines.some((line) => /=/.test(line))) return { format: lines.some((line) => /=\s*(["'[{]|(true|false)\s*$)/.test(line)) || lines.some((line) => /^\s*\[\[/.test(line)) ? "toml" : "ini" };
  if (!noYAML && lines.some((line) => /^\s*(- |[^\s:#][^:]*:(\s|$))/.test(line)) && lines.every((line) => /^\s|^(---|\.\.\.|#|- |-$|[^:]+:(\s|$)|["'\]}])/.test(line))) return { format: "yaml" };
  return { format: "text" };
}

// pickFormatOf is the format of a collector as its transform and its decoder
// say it, by its name in pickFormats, or "" for one that is none of them.
function pickFormatOf(transform, decoder) {
  const own = decoder === "auto" ? "" : decoder;
  for (const [name, format] of Object.entries(pickFormats)) if ((format.transform === transform || (transform === "yq" && format.transform === "jq")) && (format.decoder === own || (own === "" && ["json", "csv", "text", "html-css"].includes(name)))) return name;
  return "";
}

// pickAsFormat is a collector's YAML, one with no rules, made to read the
// format that pickDetect found or that was chosen.
function pickAsFormat(yaml, { format, delimiter, header }) {
  const { decoder, transform } = pickFormats[format], lines = yaml.replace(/\s+$/, "").split(/\r?\n/);
  const keyAt = (i) => { const own = pickKeyLine.exec(lines[i]); return own && !/^\s*#/.test(lines[i]) ? { column: own[1].length, key: own[3] } : null; };
  const top = Math.min(...lines.map((_, i) => keyAt(i)).filter(Boolean).slice(0, 1).map((at) => at.column), Infinity);
  const blockOf = (name, column, from = 0, to = lines.length) => {
    for (let i = from; i < to; i++) {
      const at = keyAt(i);
      if (!at || at.column !== column || at.key !== name) continue;
      let end = i + 1;
      while (end < to && (lines[end].trim() === "" || lines[end].length - lines[end].trimStart().length > column)) end++;
      return [i, end];
    }
    return null;
  };
  const column = top === Infinity ? 0 : top, pad = " ".repeat(column);
  // A block written on one line, as in decoder: {type: json}, takes a line for each key.
  const open = (block) => {
    const own = blockOf(block, column), inline = own && /^\{(.*)\}\s*(#.*)?$/.exec((pickKeyLine.exec(lines[own[0]])[4] || "").trim());
    if (!inline) return;
    const keys = inline[1].match(/(?:"(?:[^"\\]|\\.)*"|'[^']*'|\{[^}]*\}|\[[^\]]*\]|[^,])+/g) || [];
    lines.splice(own[0], 1, pad + block + ":", ...keys.map((key) => key.trim()).filter(Boolean).map((key) => pad + "  " + key));
  };
  // The column of a block's keys, which a comment may come before.
  const innerOf = (own) => {
    for (let i = own[0] + 1; i < own[1]; i++) if (keyAt(i)) return keyAt(i).column;
    return column + 2;
  };
  const put = (block, key, value, before) => {
    open(block);
    const own = blockOf(block, column);
    if (!own) { const next = before && blockOf(before, column); lines.splice(next ? next[0] : lines.length, 0, pad + block + ":", pad + "  " + key + ": " + value); return; }
    const inner = innerOf(own), type = blockOf(key, inner, own[0] + 1, own[1]);
    lines.splice(type ? type[0] : own[0] + 1, type ? type[1] - type[0] : 0, " ".repeat(inner) + key + ": " + value);
  };
  const drop = (block, key) => {
    const own = blockOf(block, column), at = blockOf(key, innerOf(own), own[0] + 1, own[1]);
    if (at) lines.splice(at[0], at[1] - at[0]);
  };
  put("transform", "type", transform, "metrics");
  put("decoder", "type", decoder, "transform");
  // Prometheus text needs no rules, and a metrics block without any is refused.
  const metrics = format === "prometheus" && blockOf("metrics", column);
  if (metrics && metrics[1] === metrics[0] + 1) lines.splice(metrics[0], 1);
  // What the last CSV pasted needed, the next may not. A setting of another
  // decoder or transform is refused beside this one.
  for (const key of ["csv", "yaml", "graphite", "binary", "protobuf"]) if (key === "csv" || key !== decoder) drop("decoder", key);
  if (transform !== "xpath") drop("transform", "namespaces");
  const written = [...(delimiter && delimiter !== "," ? ["delimiter: " + JSON.stringify(delimiter)] : []), ...(header === false ? ["header: false"] : [])];
  if (format === "csv" && written.length) {
    const own = blockOf("decoder", column), inner = innerOf(own), inside = " ".repeat(inner);
    lines.splice(blockOf("type", inner, own[0] + 1, own[1])[1], 0, inside + "csv:", ...written.map((line) => inside + "  " + line));
  }
  return lines.join("\n") + "\n";
}
