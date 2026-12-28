// Listen, and going back to the page a button was on. Everything else is htmx.
document.addEventListener('click', (e) => {
  const button = e.target.closest('[data-listen]');
  if (!button) return;
  const busy = speechSynthesis.speaking;
  speechSynthesis.cancel();
  if (!busy) speechSynthesis.speak(Object.assign(new SpeechSynthesisUtterance(button.dataset.listen), { lang: 'en-US' }));
});
document.addEventListener('submit', (e) => {
  for (const field of e.target.querySelectorAll('[data-here]')) {
    const star = document.querySelector('#panel a[href^="https://github.com/"]');
    field.value = location.pathname === '/repos' && star ? `/repos?star=${encodeURIComponent(star.pathname.slice(1))}` : location.pathname + location.search;
  }
});
document.addEventListener('htmx:afterSettle', (e) => { // on a phone the panel is above the tiles
  if (e.target.id === 'panel' && innerWidth <= 860) e.target.scrollIntoView({ behavior: 'smooth' });
});
addEventListener('pagehide', () => speechSynthesis.cancel());
