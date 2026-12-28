  // typedTables makes the tables of content that say they sort and filter do
  // so, as pagekit.SortableScript says. It returns what swaps new content in
  // and keeps their order and filter; arrange is that of the page's own table.
  function typedTables(content, arrange) {
    const arranged = new Set();
    const add = () => {
      for (const table of content.querySelectorAll("table[data-sortable]")) {
        if (arranged.has(table.id)) continue;
        arranged.add(table.id);
        const inner = arrange, own = sortable(content, table.id, table.id + "-filter", table.dataset.sortable);
        arrange = (swapIn) => own(() => inner(swapIn));
      }
    };
    add();
    return (swapIn) => {
      arrange(swapIn);
      add();
    };
  }
  // With several chained collectors a dropdown chooses the one shown: at
  // first the one a link's #chain-<name> names, else the first whose last
  // trip failed, else the first that made one. A refresh, after which the
  // function returned is called, keeps it. Without JavaScript they all show,
  // one under the other.
  function chainPicker(content) {
    let shown = "";
    // A trip that was closed stays so after a refresh, which opens the first
    // of new content, and one that was open is kept open.
    const open = new Map();
    function keepTrips() {
      for (const trip of content.querySelectorAll("details.trip")) {
        if (open.has(trip.id)) trip.open = open.get(trip.id);
        else open.set(trip.id, trip.open);
      }
    }
    content.addEventListener("toggle", (event) => {
      if (event.target.matches("details.trip")) open.set(event.target.id, event.target.open);
    }, true);
    function show() {
      keepTrips();
      const select = document.getElementById("chained-collector");
      if (!select) return;
      const options = [...select.options];
      if (!options.some((option) => option.value === shown)) shown = (options.find((option) => option.dataset.trip === "failed") || options.find((option) => "trip" in option.dataset) || options[0]).value;
      select.value = shown;
      select.closest(".chain-pick").hidden = false;
      for (const chain of content.querySelectorAll("section.chain")) chain.hidden = chain.id !== "chain-" + shown;
    }
    function showLinked() {
      let id = location.hash.slice(1);
      try { id = decodeURIComponent(id); } catch { return; }
      const linked = document.getElementById(id);
      if (!linked || !linked.matches("section.chain")) return;
      shown = id.slice("chain-".length);
      show();
      linked.scrollIntoView();
    }
    content.addEventListener("change", (event) => {
      if (event.target.id !== "chained-collector") return;
      shown = event.target.value;
      show();
    });
    show();
    showLinked();
    addEventListener("hashchange", showLinked);
    return show;
  }
