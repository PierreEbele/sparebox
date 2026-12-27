'use strict';
const words = {
  en: {
    now: 'Running now', recent: 'Recent jobs', none: 'No job yet. They will show up here.', lend: 'What this computer lends',
    cores: 'Cores', memory: 'Memory', card: 'NVIDIA card', cardNote: 'Only for jobs that ask for it', noCard: 'No usable card here', save: 'Save', undo: 'Undo',
    on: 'Turn on', off: 'Turn off', pause: 'Pause', resume: 'Resume', stop: 'Stop this job', sure: 'Really stop?', sureOff: 'Stop the job and turn off?',
    ready: 'Your computer is free', readyD: 'No agent is using this computer: you can turn it off.', busy: n => n > 1 ? `${n} jobs running` : 'One job running',
    busyD: 'Do not turn your computer off.', lastD: 'Do not turn your computer off. It will pause after that.',
    paused: 'Paused', pausedD: 'It takes no job: you can turn your computer off.', isOff: 'sparebox is off', offD: 'Agents cannot use your computer. You can turn it off.',
    looking: 'Looking for the server', lookingD: 'It tries again on its own every few seconds.', stopped: 'Not running', stoppedD: 'Turn it on to lend this computer again.',
    'busy with other work': 'You are using a lot of processor. It goes on by itself when you use less.', 'disk almost full': 'The disk is almost full. It goes on by itself once there is room.', 'disk too small for its settings': 'The disk is too small for the min-free setting: it takes no job.', 'cannot start a box': 'It cannot start a box, so it takes no job. Run "sparebox worker check".',
    starting: 'Starting', 'installing tools': 'Installing tools', 'receiving files': 'Receiving files', computing: 'Computing', 'sending results': 'Sending results',
    of: 'of', cpu: 'Processor', gpuJob: 'with the graphics card', good: 'Done', bad: c => `Failed (code ${c})`, late: 'Too long', disk: 'Too much disk', cut: 'Stopped', lost: 'Not finished',
    gb: 'GB', mb: 'MB', closed: 'This window is no longer connected. Open it again from the icon.', failed: 'That did not work: ',
  },
  fr: {
    now: 'En ce moment', recent: 'Derniers calculs', none: 'Aucun calcul pour l’instant. Ils apparaîtront ici.', lend: 'Ce que ce PC prête',
    cores: 'Cœurs', memory: 'Mémoire', card: 'Carte NVIDIA', cardNote: 'Seulement pour les calculs qui la demandent', noCard: 'Aucune carte utilisable ici', save: 'Enregistrer', undo: 'Annuler',
    on: 'Allumer', off: 'Couper', pause: 'Pause', resume: 'Reprendre', stop: 'Arrêter ce calcul', sure: 'Vraiment arrêter ?', sureOff: 'Arrêter le calcul et couper ?',
    ready: 'Ton PC est libre', readyD: 'Aucun agent n’utilise ton PC : tu peux l’éteindre.', busy: n => n > 1 ? `${n} calculs en cours` : 'Un calcul en cours',
    busyD: 'N’éteins pas ton PC.', lastD: 'N’éteins pas ton PC. La pause viendra après.',
    paused: 'En pause', pausedD: 'Il ne prend aucun calcul : tu peux l’éteindre.', isOff: 'sparebox est coupé', offD: 'Les agents ne peuvent pas utiliser ton PC. Tu peux l’éteindre.',
    looking: 'Recherche du serveur', lookingD: 'Un nouvel essai se fait tout seul toutes les quelques secondes.', stopped: 'Arrêté', stoppedD: 'Allume-le pour prêter de nouveau ce PC.',
    'busy with other work': 'Tu utilises beaucoup le processeur. La reprise se fera toute seule.', 'disk almost full': 'Le disque est presque plein. La reprise se fera toute seule quand il y aura de la place.', 'disk too small for its settings': 'Le disque est trop petit pour le réglage min-free : il ne prend aucun calcul.', 'cannot start a box': 'Il n’arrive pas à démarrer une boîte, donc il ne prend aucun calcul. Lance « sparebox worker check ».',
    starting: 'Démarrage', 'installing tools': 'Installation des outils', 'receiving files': 'Réception des fichiers', computing: 'Calcul', 'sending results': 'Envoi des résultats',
    of: 'sur', cpu: 'Processeur', gpuJob: 'avec la carte graphique', good: 'Réussi', bad: c => `Échec (code ${c})`, late: 'Trop long', disk: 'Trop de disque', cut: 'Arrêté', lost: 'Pas terminé',
    gb: 'Go', mb: 'Mo', closed: 'Cette fenêtre n’est plus reliée. Rouvre-la depuis l’icône.', failed: 'Cela n’a pas marché : ',
  },
};
const $ = id => document.getElementById(id);
let t = words.en, lang = 'en', key = '', last = null, sure = '', sureTimer = 0, editing = false;

// Commands come from agents: they are always set as text, never as HTML.
function el(tag, text, cls) {
  const e = document.createElement(tag);
  if (text !== undefined) e.textContent = text;
  if (cls) e.className = cls;
  return e;
}
const num = (n, d = 1) => n.toLocaleString(lang, { maximumFractionDigits: d });
const size = mb => mb >= 1024 ? `${num(mb / 1024)} ${t.gb}` : `${num(mb, 0)} ${t.mb}`;
function span(s) {
  s = Math.max(0, Math.round(s));
  if (s < 60) return `${s} s`;
  if (s < 3600) return `${Math.floor(s / 60)} min ${s % 60} s`;
  return `${Math.floor(s / 3600)} h ${Math.floor(s % 3600 / 60)} min`;
}
function when(at, now) {
  const r = new Intl.RelativeTimeFormat(lang, { numeric: 'auto' }), d = at - now;
  if (d > -60) return r.format(0, 'second');
  if (d > -3600) return r.format(Math.round(d / 60), 'minute');
  if (d > -86400) return r.format(Math.round(d / 3600), 'hour');
  return r.format(Math.round(d / 86400), 'day');
}

async function post(path, body) {
  const r = await fetch(path, { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Sparebox-Key': key }, body: JSON.stringify(body) });
  if (!r.ok && r.status !== 409) throw new Error(r.status);
  return r;
}

async function act(button, order) {
  button.disabled = true;
  sure = '';
  $('error').hidden = true;
  try {
    const { error } = await (await post('/api/do', order)).json();
    if (error) throw new Error(error);
    return true;
  } catch (e) {
    $('error').textContent = t.failed + e.message;
    $('error').hidden = false;
    return false;
  } finally {
    button.disabled = false;
  }
}

// A button that stops work asks once more, in place.
function button(id, label, order, ask) {
  const b = el('button', ask && sure === id ? ask : label, ask && sure === id ? 'sure' : '');
  b.type = 'button';
  b.dataset.id = id;
  b.onclick = () => {
    if (ask && sure !== id) {
      sure = id;
      clearTimeout(sureTimer);
      sureTimer = setTimeout(() => { sure = ''; draw(last); }, 4000);
      draw(last);
    } else act(b, order);
  };
  return b;
}

// Redraw a part only when it changes, and keep the keyboard focus where it was.
const shown = {};
function fill(id, sign, make) {
  if (shown[id] === sign) return;
  shown[id] = sign;
  const focus = document.activeElement?.dataset?.id;
  $(id).replaceChildren(...make());
  if (focus) [...$(id).querySelectorAll('button')].find(b => b.dataset.id === focus)?.focus();
}

function meter(name, used, max, text) {
  const d = el('div'), bar = el('div', undefined, 'bar'), full = el('i');
  full.style.width = `${Math.min(used / max, 1) * 100}%`;
  bar.setAttribute('aria-hidden', 'true'); // the text above says it
  bar.append(full);
  d.append(el('span', name), el('span', text), bar);
  return d;
}

function draw(s) {
  last = s;
  if (s.lang !== lang || !document.title.includes(s.name)) {
    lang = s.lang;
    t = words[lang];
    document.documentElement.lang = lang;
    document.title = `sparebox, ${s.name}`;
  }
  for (const e of document.querySelectorAll('[data-t]')) if (e.textContent !== t[e.dataset.t]) e.textContent = t[e.dataset.t];
  const n = s.jobs.length, alive = s.state !== 'off' && s.state !== 'stopped';
  let title, detail, tone = '';
  if (s.state === 'off') [title, detail, tone] = [t.isOff, t.offD, 'off'];
  else if (s.state === 'stopped') [title, detail, tone] = [t.stopped, t.stoppedD, 'off'];
  else if (n) [title, detail] = [t.busy(n), s.by_owner ? t.lastD : t.busyD];
  else if (s.state === 'looking') [title, detail, tone] = [t.looking, t.lookingD, 'wait'];
  else if (s.state === 'paused') [title, detail, tone] = [t.paused, s.by_owner ? t.pausedD : t[s.paused] || s.paused, 'wait'];
  else [title, detail] = [t.ready, t.readyD];
  $('state').className = `state ${tone} ${n && alive ? 'busy' : ''}`;
  if ($('title').textContent !== title) $('title').textContent = title;
  if ($('detail').textContent !== detail) $('detail').textContent = detail;
  fill('power', [lang, alive, s.by_owner, n > 0, sure === 'off'].join(), () => alive
    ? [button('pause', s.by_owner ? t.resume : t.pause, { action: s.by_owner ? 'resume' : 'pause' }), button('off', t.off, { action: 'off' }, n ? t.sureOff : '')]
    : [button('on', t.on, { action: 'on' })]);

  $('now').hidden = !n;
  fill('jobs', JSON.stringify([lang, s.jobs, s.now, sure]), () => s.jobs.map(j => {
    const li = el('li'), code = el('code', j.command), m = el('div', undefined, 'meters');
    code.title = j.command;
    m.append(meter(t.cpu, j.used_cpu, j.cpus, `${num(j.used_cpu)} ${t.of} ${num(j.cpus)}`), meter(t.memory, j.used_mb, j.memory_mb, `${size(j.used_mb)} ${t.of} ${size(j.memory_mb)}`));
    li.append(code, el('p', [`${t[j.phase] || j.phase}, ${span(s.now - j.since)}`, j.gpu ? t.gpuJob : ''].filter(Boolean).join(', '), 'about'), m,
      button('stop ' + j.ref, t.stop, { action: 'stop', ref: j.ref }, t.sure));
    return li;
  }));

  $('none').hidden = s.recent.length > 0;
  fill('recent', JSON.stringify([lang, s.recent, Math.floor(s.now / 20)]), () => s.recent.map(j => {
    // The same codes may come from the command itself: a reason means that sparebox decided.
    const [cls, text] = j.code === 0 ? ['', t.good] : j.reason && { 75: ['cut', t.lost], 122: ['bad', t.disk], 124: ['bad', t.late], 130: ['cut', t.cut] }[j.code] || ['bad', t.bad(j.code)];
    const li = el('li', undefined, cls), code = el('code', j.command);
    code.title = j.command;
    li.append(code, el('b', text), el('small', `${when(j.end, s.now)}, ${span(j.end - j.start)}`));
    return li;
  }));
  if (!editing) load(s);
}

function load(s) {
  $('cpus').max = s.max_cpus;
  $('memory').max = Math.floor(s.max_mb / 1024) || 1;
  $('cpus').value = s.cpus;
  $('memory').value = s.memory_mb / 1024;
  $('gpu').checked = s.gpu;
  $('gpu').disabled = !s.card && !s.gpu;
  $('card-note').textContent = s.card ? t.cardNote : t.noCard;
  label(s.cpus, s.memory_mb);
  $('save').hidden = true;
}
function label(cpus, mb) {
  $('cpus-text').textContent = `${num(cpus)} ${t.of} ${last.max_cpus}`;
  $('memory-text').textContent = `${size(mb)} ${t.of} ${size(Math.round(last.max_mb / 1024) * 1024)}`;
}
// A slider left alone keeps the exact value set by hand, such as 0.5 core.
const wanted = () => ({
  cpus: touched.has('cpus') ? +$('cpus').value : last.cpus,
  memory_mb: touched.has('memory') ? $('memory').value * 1024 : last.memory_mb,
  gpu: $('gpu').checked,
});
const touched = new Set();
$('settings').oninput = e => {
  editing = true;
  touched.add(e.target.id);
  const w = wanted();
  label(w.cpus, w.memory_mb);
  $('save').hidden = false;
};
$('settings').onreset = e => { e.preventDefault(); editing = false; touched.clear(); load(last); };
$('settings').onsubmit = async e => {
  e.preventDefault();
  const w = wanted();
  if (await act(e.submitter, { action: 'settings', ...w })) {
    Object.assign(last, w);
    editing = false;
    touched.clear();
    load(last);
  }
};

function over() {
  t = words[navigator.language.startsWith('fr') ? 'fr' : 'en'];
  $('main').hidden = true;
  $('over').textContent = t.closed;
  $('over').hidden = false;
  window.close(); // works only in a window of its own, the message stays elsewhere
}

(async () => {
  try {
    const token = location.hash.slice(1);
    history.replaceState(null, '', '/');
    if (token) {
      key = (await (await post('/api/enter', { token })).json()).key;
      sessionStorage.setItem('key', key); // for a reload of this tab only
    } else key = sessionStorage.getItem('key') || '';
    const read = (await post('/api/state', {})).body.pipeThrough(new TextDecoderStream()).getReader();
    for (let rest = ''; ;) {
      const { value, done } = await read.read();
      if (done) break;
      const lines = (rest + value).split('\n');
      rest = lines.pop();
      if (lines.length) {
        draw(JSON.parse(lines.at(-1)));
        $('main').hidden = false;
      }
    }
  } catch (e) { console.error(e); }
  over();
})();
