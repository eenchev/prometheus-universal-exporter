// late says that something is awaited, once it has taken lateAfter: what
// comes sooner changes nothing on the page, so nothing flickers. It calls
// show then, and returns done, to call when what was awaited came, failed or
// was given up, which calls clear if show was called.
const lateAfter = 300;
function late(show, clear) {
  let shown = false;
  const timer = setTimeout(() => { shown = true; show(); }, lateAfter);
  return () => {
    clearTimeout(timer);
    if (shown) clear();
    shown = false;
  };
}
// lateButton draws the button or link pressed as busy while late.
const lateButton = (button) => late(() => button.setAttribute("aria-busy", "true"), () => button.removeAttribute("aria-busy"));
// lateAnswer shows lines, a .to-come of the answer's place, while late, and
// counts the seconds after the text of said. The count is not read out: said
// may be a live region.
function lateAnswer(said, lines) {
  const started = performance.now(), count = document.createElement("span");
  let ticks = 0;
  count.setAttribute("aria-hidden", "true");
  const tick = () => { const s = Math.floor((performance.now() - started) / 1000); if (s > 0) count.textContent = " " + s + " s"; };
  return late(() => {
    if (lines) lines.hidden = false;
    said.append(count);
    ticks = setInterval(tick, 250);
  }, () => {
    if (lines) lines.hidden = true;
    clearInterval(ticks);
    count.remove();
  });
}
