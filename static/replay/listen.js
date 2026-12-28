// Reads a Review aloud: the recording if there is one, or else the browser's own voice. The dashboard uses this file too.
let recording = null;

// Says whether something was being read.
function hush() {
  const busy = speechSynthesis.speaking || Boolean(recording && !recording.ended);
  recording?.pause();
  recording = null;
  speechSynthesis.cancel();
  return busy;
}

function listen(src, text) {
  if (hush()) return;
  const mine = recording = new Audio(src);
  mine.play().catch(() => {
    if (recording !== mine) return; // it was stopped
    recording = null;
    speechSynthesis.speak(Object.assign(new SpeechSynthesisUtterance(text), { lang: 'en-US' }));
  });
}
addEventListener('pagehide', hush);
