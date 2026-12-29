  function sortable(content, tableID, filterID, noun) {
    let column = -1, down = false;
    // A box that opens with a filter in force, the server's, keeps it.
    let typed = (document.getElementById(filterID) || content).getAttribute("value") || "";
    function arrange(typing) {
      const table = content.querySelector("table#" + tableID), box = document.getElementById(filterID);
      if (!table) return;
      if (box) {
        box.value = typed;
        box.form.hidden = false;
        if (typing) {
          box.focus();
          box.setSelectionRange(typing[0], typing[1]);
        }
      }
      const heads = table.tHead.rows[table.tHead.rows.length - 1].cells, body = table.tBodies[0];
      if (!table.classList.contains("sortable")) {
        for (const head of heads) {
          const button = document.createElement("button");
          button.type = "button";
          button.append(...head.childNodes);
          head.append(button);
        }
        table.classList.add("sortable");
      }
      const numeric = column >= 0 && heads[column].dataset.sort === "num";
      const key = (row) => {
        const cell = row.cells[column];
        return numeric ? Number(cell.dataset.value) : cell.textContent.trim();
      };
      const rows = Array.from(body.rows).sort((x, y) => {
        let c = 0;
        if (column >= 0) c = numeric ? key(x) - key(y) : textOrder(key(x), key(y));
        if (down) c = -c;
        return c || Number(x.dataset.order) - Number(y.dataset.order);
      });
      for (const row of rows) body.appendChild(row);
      markSorted(heads, heads[column], down);
      const needle = typed.trim().toLowerCase();
      let shown = 0;
      for (const row of rows) {
        row.hidden = needle !== "" && !(row.dataset.match || "").toLowerCase().includes(needle);
        if (!row.hidden) shown++;
      }
      const count = content.querySelector('[data-rows-of="' + tableID + '"]');
      const of = count && count.dataset.noun || noun;
      if (count) count.textContent = needle === "" ? "" : shown === 0 ? "None of the " + of + " holds what is typed in the filter." : shown + " of the " + rows.length + " " + of + " match.";
    }
    content.addEventListener("click", (event) => {
      const button = event.target.closest("table#" + tableID + " th button");
      if (!button) return;
      const at = button.parentElement.cellIndex;
      down = at === column ? !down : false;
      column = at;
      arrange();
      button.focus();
    });
    content.addEventListener("input", (event) => {
      if (event.target.id !== filterID) return;
      typed = event.target.value;
      arrange();
    });
    content.addEventListener("submit", (event) => {
      // A form marked data-all asks the server, which looks through every row.
      if (event.target.contains(document.getElementById(filterID)) && !("all" in event.target.dataset)) event.preventDefault();
    });
    arrange();
    // The page calls this after it swaps new content in.
    return (swapIn) => {
      const box = document.getElementById(filterID);
      const typing = box && document.activeElement === box ? [box.selectionStart, box.selectionEnd] : null;
      swapIn();
      arrange(typing);
    };
  }
