// Zeitzone des Browsers: Server rendert Zeiten in seiner Zone —
// <time data-ts="unix"> wird clientseitig lokal umformatiert.
// data-fmt="hm" = nur HH:MM (Monatszellen); sonst Datum+Uhrzeit.
// Ohne JS bleibt die Server-Anzeige (graceful degradation).
document.addEventListener('DOMContentLoaded', () => {
  document.querySelectorAll('time[data-ts]').forEach(el => {
    const d = new Date(Number(el.dataset.ts) * 1000);
    const opt = el.dataset.fmt === 'hm'
      ? { hour: '2-digit', minute: '2-digit' }
      : { day: '2-digit', month: '2-digit', year: 'numeric',
          hour: '2-digit', minute: '2-digit', timeZoneName: 'short' };
    el.textContent = d.toLocaleString(undefined, opt);
    el.title = d.toString(); // volle Zone im Tooltip
  });
});
