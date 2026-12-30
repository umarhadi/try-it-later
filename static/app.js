// Listen, copying a command, and going back to the page a button was on. Everything else is htmx.
document.addEventListener('click', (e) => {
  const button = e.target.closest('[data-listen]');
  if (button) listen(button.dataset.voice, button.dataset.listen);
  const copy = e.target.closest('[data-copy]');
  if (copy) navigator.clipboard.writeText(copy.dataset.copy).then(() => { copy.textContent = 'Copied'; }, () => { copy.textContent = "Couldn't copy"; });
});
document.addEventListener('submit', (e) => {
  if (e.target.dataset.wait) { // the answer takes a while
    const button = e.target.querySelector('button');
    button.disabled = true;
    button.textContent = `${e.target.dataset.wait}…`;
  }
  for (const field of e.target.querySelectorAll('[data-here]')) {
    const star = document.querySelector('#panel a[href^="https://github.com/"]');
    field.value = star ? `/repos?star=${encodeURIComponent(star.pathname.slice(1))}` : location.pathname + location.search;
  }
});
document.addEventListener('htmx:afterSettle', (e) => { // on a phone the panel is above the tiles
  if (e.target.id === 'panel' && innerWidth <= 860) e.target.scrollIntoView({ behavior: 'smooth' });
});
