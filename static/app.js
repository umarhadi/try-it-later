// Listen, copying a command, asking before something is deleted, and what a page needs when htmx loads it. Everything else is htmx.
document.addEventListener('click', (e) => {
  const button = e.target.closest('[data-listen]');
  if (button) listen(button.dataset.voice, button.dataset.listen);
  const copy = e.target.closest('[data-copy]');
  if (copy) navigator.clipboard.writeText(copy.dataset.copy).then(() => { copy.textContent = 'Copied'; }, () => { copy.textContent = "Couldn't copy"; });
});
document.addEventListener('submit', (e) => { // before htmx, which doesn't know a new form yet in its first moments
  const form = e.target;
  for (const field of form.querySelectorAll('[data-here]')) { // the page to go back to
    const star = document.querySelector('#panel a[href^="https://github.com/"]');
    field.value = star ? `/repos?star=${encodeURIComponent(star.pathname.slice(1))}` : location.pathname + location.search;
  }
  const ask = form.matches('[data-confirm]') ? form : form.querySelector('[data-confirm]:checked');
  if (!ask || form.sure) return;
  e.preventDefault();
  e.stopPropagation();
  sure(ask.dataset).then((yes) => {
    form.sure = yes;
    if (yes) form.requestSubmit();
    form.sure = false;
  });
}, true);

const el = (tag, props, ...children) => { const node = Object.assign(document.createElement(tag), props); node.append(...children); return node; };

// Asks on top of the page. Resolves with true or false.
function sure({ confirm, about, yes }) {
  const box = el('dialog', { className: 'sure' }, el('form', { method: 'dialog' }, el('h2', { id: 'sure', textContent: confirm }), el('p', { textContent: about }),
    el('div', { className: 'buttons' }, el('button', { className: 'btn btn-secondary btn-lg', autofocus: true, textContent: 'Cancel' }), el('button', { className: 'btn btn-danger btn-lg', value: 'yes', textContent: yes }))));
  box.setAttribute('aria-labelledby', 'sure');
  box.addEventListener('click', (e) => { if (e.target === box) box.close(); }); // beside the box
  document.body.append(box);
  box.showModal();
  return new Promise((ok) => box.addEventListener('close', () => { box.remove(); ok(box.returnValue === 'yes'); }));
}

const waiting = (form) => form.dataset?.wait && form.querySelector('button');
document.addEventListener('htmx:beforeRequest', (e) => { // the answer takes a while
  const button = waiting(e.target);
  if (!button) return;
  button.dataset.label = button.textContent;
  button.textContent = `${e.target.dataset.wait}…`;
  button.disabled = true;
});
function complain(e) {
  const button = waiting(e.target);
  if (button) {
    button.textContent = button.dataset.label;
    button.disabled = false;
  }
  if (!e.target.matches('a, form')) return; // something in the background, which tries again by itself
  document.querySelector('main > .say')?.remove();
  const note = el('p', { className: 'say', textContent: e.detail.xhr.responseText || "The dashboard didn't answer. Try again in a moment." });
  note.setAttribute('role', 'alert');
  document.querySelector('main')?.prepend(note);
  note.scrollIntoView({ block: 'center' });
}
document.addEventListener('htmx:responseError', complain);
document.addEventListener('htmx:sendError', complain);
document.addEventListener('ended', () => htmx.ajax('GET', location.pathname + location.search, { target: 'body', swap: 'innerHTML' })); // what was running is over
document.addEventListener('htmx:beforeSwap', (e) => { if (e.target === document.body) hush(); }); // nothing goes on talking on another page
document.addEventListener('htmx:afterSettle', (e) => { // on a phone the panel is above the tiles
  if (e.target.id === 'panel' && innerWidth <= 860) e.target.scrollIntoView({ behavior: 'smooth' });
});
