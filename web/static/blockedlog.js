/* HomeOwl — blocked devices that tried to connect (blockedlog.go), on Devices › All devices › Blocked: a device
   blocked by mistake keeps trying, and each try is in UniFi's event log (or the access points' syslog). Admins only.
   Depends on core.js and app.js. */
"use strict";

S.blockedLog = null; S.blockedLogAt = 0; S.blockedLogDays = 7;

async function loadBlockedLog() {
  S.blockedLogAt = Date.now();
  try { S.blockedLog = await api(`/api/blocked-log?days=${S.blockedLogDays}`); } catch (err) { S.blockedLog = { error: err.message }; }
  const el = $("#blocked-log"); if (el) el.innerHTML = blockedLogHTML();
}

const BL_WHY = { approval: "Blocked by device approval", kept: "Kept blocked (device approval)", unifi: "Blocked in UniFi" };

function blockedLogHTML() {
  if (Date.now() - S.blockedLogAt > 60000) loadBlockedLog();
  const r = S.blockedLog;
  if (!r) return `<div class="card section"><p class="muted">Looking for blocked devices that tried to connect…</p></div>`;
  if (r.error) return `<div class="card section"><p class="muted">${esc(r.error)}</p></div>`;
  const tried = arr(r.devices).filter(d => d.attempts > 0);
  const days = [1, 7, 30].map(n => `<option value="${n}" ${n === r.days ? "selected" : ""}>${n === 1 ? "last day" : `last ${n} days`}</option>`).join("");
  const src = r.syslog ? "UniFi's event log and the syslog HomeOwl receives" : "UniFi's event log";
  const act = d => d.why === "unifi"
    ? actBtn({ kind: "stacmd", cmd: "unblock-sta", mac: d.mac, label: d.name || d.mac, description: `Unblock ${d.name || d.mac}` }, "Unblock")
    : `<button class="btn sm primary" data-apv="${esc(d.mac)}">Approve</button>`;
  const row = d => `<div class="ap-block bl-row"><div><b>${esc(d.name || d.mac)}</b> <span class="fine muted mono">${esc(d.mac)}</span>
      ${d.mistake ? `<span class="tag warn" title="It keeps trying: tried ${plural(d.attempts, "time")} on ${plural(d.days, "day")}">keeps trying</span>` : ""}
      <div class="fine muted">${esc(BL_WHY[d.why] || "Blocked")}${d.since ? ` ${esc(ago(d.since))}` : ""} · tried ${plural(d.attempts, "time")}, last ${esc(ago(d.last))}</div>
      <details class="fine bl-more"><summary>What the logs say</summary><ul>${arr(d.recent).map(x => `<li><span class="muted">${esc(fmtTime(x.ts))}</span> ${esc(x.key && x.source !== "syslog" ? x.key + ": " : "")}${esc(x.msg)}</li>`).join("")}</ul></details></div>
    <div class="btnrow">${act(d)}</div></div>`;
  return `<div class="card section"><h2>Tried to connect <span class="fine muted">${tried.length} of ${plural(r.blocked, "blocked device")}</span></h2>
    <p class="fine muted">Blocked devices that showed up in ${src} after they were blocked. One that keeps trying may be blocked by mistake, like a family phone with a new private address.
      <label class="bl-days">Show the <select id="bl-days">${days}</select></label></p>
    ${!r.analytics ? `<p class="msg warn">This needs Analytics, which keeps UniFi's event log: set it up in Analytics › Overview.</p>`
      : tried.length ? `<div class="ap-blocks">${tried.map(row).join("")}</div>` : `<p class="fine muted">${r.blocked ? "None of them tried in this time." : "No blocked devices."}</p>`}
    ${r.analytics && !r.syslog ? `<p class="fine muted">UniFi's event log doesn't have every refused try. With UniFi syslog sent to HomeOwl (Analytics › Overview › Analytics &amp; logs), and the access points allowed as senders there, the access points' own lines count too.</p>` : ""}</div>`;
}

document.addEventListener("change", e => { if (e.target.id === "bl-days") { S.blockedLogDays = +e.target.value; loadBlockedLog(); } });
document.addEventListener("click", e => { if (e.target.closest("#blocked-log [data-apv]")) S.blockedLogAt = 0; }, true); // reload after Approve
