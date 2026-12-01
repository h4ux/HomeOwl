/* HomeOwl — Tuya alert rules (tuyarules.go): "on for longer than 2 hours", "temperature above 30", "offline for a
   day", for one device or every device; an alert each time, and optionally the switch turned off. Admins only.
   The rules card sits on Smart › Tuya; each device card's bell opens that device's rules. Depends on tuya.js. */
"use strict";

const TR_WHEN = [["on_for", "On for longer than"], ["off_for", "Off for longer than"], ["turned_on", "Turned on"], ["turned_off", "Turned off"],
  ["above", "A reading above"], ["below", "A reading below"], ["offline_for", "Offline for longer than"]];
const TR_READ = { power: "Power", voltage: "Voltage", current: "Current", energy: "Energy", temperature: "Temperature", humidity: "Humidity", battery: "Battery", brightness: "Brightness" };
const trTimed = w => ["on_for", "off_for", "offline_for"].includes(w);
const trRules = () => arr(S.tuya?.rules?.rules);
const trDev = id => arr(S.tuya?.devices).find(x => x.id === id);
const trMin = m => !m ? "" : m % 1440 === 0 ? plural(m / 1440, "day") : m % 60 === 0 ? plural(m / 60, "hour") : plural(m, "minute");
const trHour = h => `${String(h).padStart(2, "0")}:00`;

// a rule in words: "Boiler · on for longer than 2 hours, 22:00–06:00 · turns it off"
function trText(r, withDev) {
  const d = trDev(r.device), sw = r.switch && d ? arr(d.switches).find(s => s.code === r.switch) : null;
  const who = r.device === "*" ? "Any device" : d ? d.name : "A removed device";
  const rd = d && arr(d.readings).find(x => x.key === r.reading), lim = `${r.value}${rd?.unit ? (rd.unit === "%" || rd.unit.startsWith("°") ? "" : " ") + rd.unit : ""}`;
  const what = { on_for: `on for longer than ${trMin(r.minutes)}`, off_for: `off for longer than ${trMin(r.minutes)}`, turned_on: "turned on", turned_off: "turned off",
    offline_for: `offline for longer than ${trMin(r.minutes)}`,
    above: `${(TR_READ[r.reading] || r.reading).toLowerCase()} above ${lim}${r.minutes ? ` for ${trMin(r.minutes)}` : ""}`,
    below: `${(TR_READ[r.reading] || r.reading).toLowerCase()} below ${lim}${r.minutes ? ` for ${trMin(r.minutes)}` : ""}` }[r.when] || r.when;
  const cap = t => t.charAt(0).toUpperCase() + t.slice(1);
  const extra = [r.from !== r.to ? `${trHour(r.from)}–${trHour(r.to)}` : "", r.repeat ? `again every ${trMin(r.repeat)}` : "", r.turn_off ? "turns it off" : ""].filter(Boolean);
  return `${withDev ? `<b>${esc(who)}</b>${sw ? ` · ${esc(sw.label)}` : ""} · ` : sw ? `<b>${esc(sw.label)}</b> · ` : ""}${esc(withDev || sw ? what : cap(what))}${extra.length ? ` <span class="fine muted">· ${esc(extra.join(" · "))}</span>` : ""}`;
}

function trState(r) {
  if (r.off) return `<span class="fine muted">Paused</span>`;
  const l = [];
  if (r.since && trTimed(r.when) || r.since && (r.when === "above" || r.when === "below")) l.push(`started ${ago(r.since)}`);
  if (r.fired) l.push(`alerted ${ago(r.fired)}`);
  return l.length ? `<span class="fine muted">${esc(l.join(" · "))}</span>` : "";
}

const trRow = (r, withDev) => `<div class="tr-row${r.off ? " off" : ""}"><div class="tr-main">${trText(r, withDev)}<div>${trState(r)}</div></div>
  <button class="btn sm ghost" data-tredit="${esc(r.id)}">Edit</button><button class="icon-btn" data-trdel="${esc(r.id)}" title="Remove" aria-label="Remove the rule">✕</button></div>`;

// the card on the Tuya page: every rule, and alerts on or off
function tuyaRulesCard(d) {
  const rl = trRules(), on = d.rules?.alerts !== false;
  return `<details class="card section" id="tr-card" ${S.trOpen ? "open" : ""}><summary><h2 style="display:inline">Alert rules</h2> <span class="fine muted">${rl.length ? plural(rl.length, "rule") : "none yet"}</span></summary>
    <p class="fine muted">Get an alert when a device has been on (or off) too long, turns on, reads above or below a number, or is offline. HomeOwl checks after each read of the devices (every ${d.mode === "cloud" ? "5" : "2"} minutes), and a rule can also turn the switch off. Each device's 🔔 shows its own rules.</p>
    <label class="check"><input type="checkbox" id="tr-alerts" ${on ? "checked" : ""}> Send these alerts <span class="fine muted">(Alerts, and ntfy, webhook or macOS where set up). Off: rules that turn switches off still do.</span></label>
    <div class="tr-list">${rl.map(r => trRow(r, true)).join("") || `<p class="fine muted">No rules yet.</p>`}</div>
    <div class="btnrow"><button class="btn sm" data-tradd="">Add a rule</button></div></details>`;
}

// a device's rules (its own, and those for every device)
function trDeviceModal(id) {
  const d = trDev(id); if (!d) return;
  const own = trRules().filter(r => r.device === id), all = trRules().filter(r => r.device === "*");
  S.trBack = id;
  openModal({ title: `${d.name}: alerts`, body: `<div class="tr-list">${own.map(r => trRow(r, false)).join("") || `<p class="fine muted">No rules for this device yet.</p>`}</div>
    ${all.length ? `<h3>For every device</h3><div class="tr-list">${all.map(r => trRow(r, false)).join("")}</div>` : ""}
    ${S.tuya?.rules?.alerts === false ? `<p class="msg warn">Rule alerts are off (Smart › Tuya › Alert rules).</p>` : ""}`,
    buttons: [{ label: "Close" }, { label: "Add a rule", cls: "primary", onClick: () => trEditModal({ device: id }) }] });
}

// add or change a rule
function trEditModal(r) {
  const devs = arr(S.tuya?.devices), fixed = !r.id && r.device && r.device !== "*" ? r.device : "";
  let m = r.minutes || 0, unit = !m ? 60 : m % 1440 === 0 ? 1440 : m % 60 === 0 ? 60 : 1;
  const rep = r.repeat || 0, runit = !rep ? 60 : rep % 1440 === 0 ? 1440 : rep % 60 === 0 ? 60 : 1;
  const units = sel => [[1, "minutes"], [60, "hours"], [1440, "days"]].map(([v, l]) => `<option value="${v}" ${v === sel ? "selected" : ""}>${l}</option>`).join("");
  const hours = sel => Array.from({ length: 24 }, (_, h) => `<option value="${h}" ${h === sel ? "selected" : ""}>${trHour(h)}</option>`).join("");
  openModal({ title: r.id ? "Change the rule" : "New alert rule", body: `<div class="grid g2">
      <label>Device<select id="tr-dev" ${fixed ? "disabled" : ""}><option value="*" ${r.device === "*" || !r.device ? "selected" : ""}>Any device</option>
        ${devs.map(x => `<option value="${esc(x.id)}" ${x.id === r.device ? "selected" : ""}>${esc(x.name)}</option>`).join("")}</select></label>
      <label>Alert when it's<select id="tr-when">${TR_WHEN.map(([v, l]) => `<option value="${v}" ${v === (r.when || "on_for") ? "selected" : ""}>${l}</option>`).join("")}</select></label>
      <label id="tr-swl">Switch<select id="tr-sw"></select></label>
      <label id="tr-rdl">Reading<select id="tr-rd"></select></label>
      <label id="tr-vall">Limit<input id="tr-val" type="number" step="any" value="${r.value ?? ""}"></label>
      <label id="tr-minl"><span id="tr-minlab">For</span><span class="tr-dur"><input id="tr-min" type="number" min="0" step="1" value="${m ? m / unit : ""}"><select id="tr-minu">${units(unit)}</select></span></label>
      <label id="tr-repl">Remind again every<span class="tr-dur"><input id="tr-rep" type="number" min="0" step="1" value="${rep ? rep / runit : ""}" placeholder="never"><select id="tr-repu">${units(runit)}</select></span></label>
      <label>Only between<span class="tr-dur"><select id="tr-from">${hours(r.from || 0)}</select> and <select id="tr-to">${hours(r.to || 0)}</select></span></label></div>
    <p class="fine muted">The same hour twice means any time. Times count from the first read that sees it, so they're good to a few minutes.</p>
    <label class="check" id="tr-offl"><input type="checkbox" id="tr-off" ${r.turn_off ? "checked" : ""}> Also turn the switch off <span class="fine muted">(logged in History › Changes)</span></label>
    <label class="check"><input type="checkbox" id="tr-pause" ${r.off ? "checked" : ""}> Paused</label>`,
    buttons: [{ label: "Cancel", onClick: () => trBack() }, { label: "Save", cls: "primary", onClick: async () => {
      const n = (i, u) => { const v = $(i).value.trim(); return v === "" ? 0 : Math.round(+v * +$(u).value); };
      const body = { id: r.id || "", device: fixed || $("#tr-dev").value, when: $("#tr-when").value, switch: $("#tr-sw").value, reading: $("#tr-rd").value,
        value: $("#tr-val").value, minutes: n("#tr-min", "#tr-minu"), repeat: n("#tr-rep", "#tr-repu"), from: +$("#tr-from").value, to: +$("#tr-to").value,
        turn_off: $("#tr-off").checked, off: $("#tr-pause").checked };
      if (await tuyaDo("rule", body, "Saved")) trBack();
    } }] });
  const draw = () => {
    const id = fixed || $("#tr-dev").value, w = $("#tr-when").value, d = trDev(id), sw = d ? arr(d.switches) : [];
    const keys = d ? arr(d.readings).map(x => x.key).filter(Boolean) : Object.keys(TR_READ);
    const isSw = ["on_for", "off_for", "turned_on", "turned_off"].includes(w), isRd = w === "above" || w === "below";
    const keepSw = $("#tr-sw").value || r.switch || "", keepRd = $("#tr-rd").value || r.reading || "";
    $("#tr-sw").innerHTML = `<option value="">${sw.length > 1 ? "Any switch" : "Its switch"}</option>${sw.length > 1 ? sw.map(s => `<option value="${esc(s.code)}" ${s.code === keepSw ? "selected" : ""}>${esc(s.label)}</option>`).join("") : ""}`;
    $("#tr-rd").innerHTML = keys.length ? keys.map(k => { const x = d && arr(d.readings).find(y => y.key === k);
      return `<option value="${esc(k)}" ${k === keepRd ? "selected" : ""}>${esc(TR_READ[k] || k)}${x ? ` (now ${esc(x.value)}${x.unit ? " " + esc(x.unit) : ""})` : ""}</option>`; }).join("") : `<option value="">This device has no readings</option>`;
    $("#tr-swl").hidden = !isSw || sw.length < 2; $("#tr-rdl").hidden = $("#tr-vall").hidden = !isRd;
    $("#tr-minl").hidden = !(trTimed(w) || isRd); $("#tr-repl").hidden = !(trTimed(w) || isRd);
    $("#tr-minlab").textContent = isRd ? "For at least (empty: at once)" : "For";
    $("#tr-offl").hidden = !(w === "on_for" || w === "above");
  };
  $("#tr-when").addEventListener("change", draw); $("#tr-dev").addEventListener("change", draw);
  draw();
}

// back to where the rule was opened from: the device's rules, or the page
const trBack = () => { if (S.trBack && trDev(S.trBack)) trDeviceModal(S.trBack); else closeModal(); };

document.addEventListener("click", async e => {
  const t = e.target;
  const bell = t.closest("[data-trdev]"); if (bell) { trDeviceModal(bell.dataset.trdev); return; }
  const add = t.closest("[data-tradd]"); if (add) { S.trBack = ""; trEditModal({ device: "*" }); return; }
  const ed = t.closest("[data-tredit]");
  if (ed) { const r = trRules().find(x => x.id === ed.dataset.tredit); if (r) { if (!t.closest("#modal")) S.trBack = ""; trEditModal(r); } return; }
  const del = t.closest("[data-trdel]");
  if (del && confirm("Remove this rule?")) { if (await tuyaDo("rule-remove", { id: del.dataset.trdel }, "Removed") && t.closest("#modal")) trBack(); }
});
document.addEventListener("change", e => { if (e.target.id === "tr-alerts") tuyaDo("rule-alerts", { on: e.target.checked }, e.target.checked ? "Rule alerts on" : "Rule alerts off"); });
document.addEventListener("toggle", e => { if (e.target.id === "tr-card") S.trOpen = e.target.open; }, true);
