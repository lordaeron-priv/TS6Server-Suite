(() => {
  const span = [...document.querySelectorAll("span")].find(
    e => (e.innerText||"").trim()==="Programmierung" && e.childElementCount===0);
  const r = span.getBoundingClientRect();
  for (const t of ["mousedown","mouseup","click","mousedown","mouseup","click","dblclick"])
    span.dispatchEvent(new MouseEvent(t,
      {bubbles:true, clientX:r.x+5, clientY:r.y+5, button:0, detail:t==="dblclick"?2:1}));
  return new Promise(res => setTimeout(() => {
    // Wer sitzt jetzt in Programmierung? Baum-Text prüfen
    res(document.body.innerText.slice(0, 1600));
  }, 1200));
})()
