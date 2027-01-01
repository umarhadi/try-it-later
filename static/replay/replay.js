// Plays back real Tryouts from data.json. Uses no model, and wakes no Bench but that of an app on show. Without one, this folder also works on a plain web host.
const stage = document.querySelector('#stage');
const dots = document.querySelector('#dots');
const calm = matchMedia('(prefers-reduced-motion: reduce)').matches;
const PLAY = 9000; // how long the steps of one Tryout take here, at most

// Every text is set as text, never as HTML: much of it comes from a model that read a stranger's repo.
function el(tag, props = {}, ...children) {
  const node = Object.assign(document.createElement(tag), props);
  node.append(...children.filter(Boolean));
  return node;
}
const many = (n, what) => `${n.toLocaleString('en')} ${what}${n === 1 ? '' : 's'}`;
const kinds = { web: 'Web app', cli: 'Command line tool', library: 'Library' };
const clock = (s) => `${Math.floor(s / 60)}:${String(Math.floor(s) % 60).padStart(2, '0')}`;
const wait = (ms) => new Promise((ok) => setTimeout(ok, calm ? Math.min(ms, 150) : ms));

function scene(name, ...children) {
  stage.replaceChildren(el('section', { className: name }, ...children));
  scrollTo(0, 0);
}

// Resolves with the value of the button that was pressed, or whose key was.
function choose(buttons) {
  return new Promise((ok) => {
    const pick = (value) => { removeEventListener('keydown', onKey); ok(value); };
    const onKey = (e) => {
      if (e.ctrlKey || e.metaKey || e.altKey) return;
      const hit = buttons.find((b) => b.key === e.key.toLowerCase());
      if (hit) pick(hit.value);
    };
    addEventListener('keydown', onKey);
    for (const b of buttons) b.node.addEventListener('click', () => pick(b.value), { once: true });
  });
}
const button = (label, kind = 'primary') => el('button', { type: 'button', className: `btn btn-${kind} btn-lg`, textContent: label });

async function play(t, n, data) {
  stage.style.setProperty('--tint', '#5a6acf');
  const count = el('b', { textContent: '0' });
  const next = button('Watch the agent try it');
  scene('waited',
    el('p', { className: 'quiet', textContent: `${t.date}${t.asked ? `, asked for by ${data.owner}` : t.byHand ? `, picked in a run that ${data.owner} started` : ', in a nightly run'}${t.wish ? `, after ${data.owner} asked for “${t.wish}”` : ''}. ${kinds[t.kind]}.` }),
    el('h1', { textContent: t.repo.split('/')[1] }),
    el('p', { className: 'huge' }, 'Starred ', t.starred, '. Tried ', count, ' ', t.waited === 1 ? 'day' : 'days', ' later.'),
    next);
  next.focus({ preventScroll: true });
  const begun = performance.now();
  (function tick(now) {
    const part = calm ? 1 : Math.min(1, Math.max(0, now - begun) / 1100);
    count.textContent = Math.round(t.waited * (1 - (1 - part) ** 3)).toLocaleString('en');
    if (part < 1) requestAnimationFrame(tick);
  })(begun);
  const go = choose([{ node: next, value: 1 }]);
  await (calm ? go : Promise.race([go, wait(3500)])); // goes on by itself
  if (t.open) fetch(t.open.replace('app?', 'app/frame?')).catch(() => {}); // so that it is awake once the steps are over

  // The steps keep their real order and proportions. Only the clock is faster.
  const list = el('ol', { className: 'steps' });
  const time = el('time', { textContent: '0:00' });
  const skip = button('Skip', 'ghost');
  const short = Math.min(PLAY, Math.max(4000, t.steps.length * 900));
  scene('trying',
    el('p', { className: 'clock' }, time, el('span', { textContent: `${t.took}, shown in ${many(Math.round(short / 1000), 'second')}` })),
    list, skip);
  let skipped = false;
  skip.addEventListener('click', () => { skipped = true; });
  const start = performance.now();
  let shown = 0;
  while (!skipped) {
    const part = calm ? 1 : Math.min(1, (performance.now() - start) / short);
    time.textContent = clock(part * t.seconds);
    while (shown < t.steps.length && (t.steps[shown].at <= part * t.seconds || part === 1)) {
      list.append(el('li', { textContent: t.steps[shown++].say }));
      while (list.children.length > 7) list.firstChild.remove();
    }
    if (part === 1) break;
    await new Promise(requestAnimationFrame);
  }
  if (!skipped) await wait(700);

  const learned = () => t.learned && el('p', { className: 'quiet', textContent: `The agent was shown what had fixed a similar problem in ${new Intl.ListFormat('en-GB').format(t.learned)}.` });
  if (t.outcome !== 'works') {
    const on = button('Next');
    scene('result', el('p', { className: `badge ${t.outcome === 'failed' ? 'red' : 'amber'}`, textContent: t.outcome === 'failed' ? "Didn't run" : 'Needs an account or key' }),
      el('h1', { textContent: t.name }), el('p', { className: 'review', textContent: t.line }), learned(),
      el('p', { className: 'quiet', textContent: t.asked ? 'An honest answer is worth having too.' : 'Its computer has been deleted. The agent goes on to the next repo.' }), on);
    on.focus({ preventScroll: true });
    await choose([{ node: on, value: 1 }]);
    return null;
  }

  if (t.accent) stage.style.setProperty('--tint', t.accent);
  const kept = button('Keep'), discarded = button('Discard', 'secondary');
  const hear = button('Listen', 'ghost');
  hear.addEventListener('click', () => listen(t.voice, t.review));
  const live = t.open && button('Try it yourself');
  if (live) kept.className = discarded.className;
  const answer = el('div', { className: 'answer' }, live, kept, discarded, hear);
  const screen = el('div', { className: 'window' }, el('img', { src: t.shot, alt: `What ${t.name} looks like` }));
  live?.addEventListener('click', async () => {
    live.remove();
    stage.firstChild.classList.add('live');
    screen.replaceChildren(el('p', { className: 'quiet', role: 'status', textContent: `Waking ${t.name}. It was asleep, so this can take 20 seconds.` }));
    try {
      const frame = await fetch(t.open.replace('app?', 'app/frame?'));
      if (!frame.ok) throw new Error(frame.status);
      screen.innerHTML = await frame.text(); // our own server's, already escaped
      screen.querySelector('iframe')?.focus(); // so that the arrow keys go to a game
    } catch {
      screen.replaceChildren(el('p', { className: 'quiet', textContent: `${t.name} didn't answer.` }));
    }
  });
  scene('result app', screen,
    el('div', { className: 'words' },
      el('p', { className: 'quiet', textContent: `Starred ${many(t.waited, 'day')} before it was tried. It took the agent ${t.took}.` }),
      el('h1', { textContent: t.name }), answer, el('p', { className: 'review', textContent: t.review }), // the buttons first, since a long review pushes them off the screen
      learned(), t.rebuilt && el('p', { className: 'quiet', textContent: `Its backup in Box works. It was restored on another computer in ${t.rebuilt}, without the agent.` })));
  const mine = await choose([{ node: kept, value: 'keep', key: 'k' }, { node: discarded, value: 'discard', key: 'd' }]);
  hush();

  const past = { keep: 'kept', discard: 'discarded' };
  const on = button(n + 1 < data.tryouts.length ? 'Next' : 'The end');
  answer.replaceChildren(el('p', { className: 'verdict', textContent: `You ${past[mine]} it. ${mine === t.chose ? `So did ${data.owner}.` : `${data.owner} ${past[t.chose]} it.`}` }), on);
  if (live?.isConnected === false && !screen.querySelector('iframe')) answer.append(live);
  on.focus({ preventScroll: true });
  await choose([{ node: on, value: 1 }]);
  return mine;
}

async function run() {
  let data;
  try {
    const answer = await fetch('data.json');
    if (!answer.ok) throw new Error(answer.status);
    data = await answer.json();
  } catch {
    scene('start', el('h1', { textContent: "The replay didn't load." }), el('p', { className: 'review', textContent: 'Reload the page to try again.' }));
    return;
  }
  const { tryouts } = data;
  if (!tryouts.length) {
    scene('start', el('h1', { textContent: 'Nothing to replay yet.' }), el('p', { className: 'review', textContent: 'The first real runs will show up here.' }),
      el('a', { className: 'btn btn-primary btn-lg', href: '../repos', textContent: 'See all repos' }));
    return;
  }
  for (;;) {
    dots.replaceChildren(...tryouts.map(() => el('li')));
    const go = button(`Play ${many(tryouts.length, 'real run')}`);
    const cover = tryouts.find((t) => t.shot);
    if (cover?.accent) stage.style.setProperty('--tint', cover.accent);
    scene(cover ? 'start app' : 'start', cover && el('div', { className: 'window' }, el('img', { src: cover.shot, alt: `What ${cover.name} looks like` })), el('div', { className: 'words' },
      el('h1', { textContent: `${data.owner} starred ${data.stars.toLocaleString('en')} repos to try later.` }),
      el('p', { className: 'huge', textContent: 'Later never came. So every night an AI agent installs up to five of them on clean cloud computers, until one works.' }),
      el('p', { className: 'review', textContent: 'Everything you are about to see really happened. For each app, you choose: keep it or discard it.' }), go));
    go.focus({ preventScroll: true });
    await choose([{ node: go, value: 1 }]);
    const mine = [];
    for (const [n, t] of tryouts.entries()) {
      dots.children[n].className = 'now';
      mine.push(await play(t, n, data));
      dots.children[n].className = 'past';
    }
    stage.style.removeProperty('--tint');
    const chosen = tryouts.map((t, n) => [t.chose, mine[n]]).filter(([, m]) => m);
    const same = chosen.filter(([a, b]) => a === b).length;
    const open = tryouts.find((t) => t.open);
    const again = button('Play again', 'ghost');
    const name = el('input', { className: 'input input-lg', name: 'name', placeholder: 'GitHub username', required: true, maxLength: 39, autocomplete: 'off', autocapitalize: 'none', spellcheck: false });
    name.setAttribute('aria-label', 'GitHub username');
    scene('end',
      el('h1', { textContent: 'Your turn.' }),
      el('p', { className: 'huge', textContent: 'What did you star and never try?' }),
      el('form', { className: 'answer', action: '../user' }, name, el('button', { className: 'btn btn-primary btn-lg', textContent: 'Show my stars' })),
      chosen.length && el('p', { className: 'review', textContent: `You kept ${chosen.filter(([, m]) => m === 'keep').length} of ${chosen.length}. ${data.owner} kept ${chosen.filter(([a]) => a === 'keep').length}. ${same === chosen.length ? 'You agreed on everything.' : `You agreed on ${same}.`}` }),
      el('p', { className: 'review', textContent: 'Somebody already built these. They only needed someone to try them.' }),
      el('div', { className: 'answer' },
        open && el('a', { className: 'btn btn-secondary btn-lg', href: open.open, target: '_blank', rel: 'noopener noreferrer', textContent: `Open ${open.name}, live` }),
        el('a', { className: 'btn btn-secondary btn-lg', href: '../repos', textContent: `See all ${data.stars.toLocaleString('en')} of ${data.owner}'s` }), again));
    await choose([{ node: again, value: 1 }]);
  }
}
run();
