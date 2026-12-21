// ---------- theme toggle ----------
(() => {
  const THEME_KEY = 'scribe-theme';
  const root = document.documentElement;
  const button = document.getElementById('themeToggle');
  const systemDark = window.matchMedia('(prefers-color-scheme: dark)');

  const effective = () => {
    const explicit = root.getAttribute('data-theme');
    if (explicit === 'dark' || explicit === 'light') return explicit;
    return systemDark.matches ? 'dark' : 'light';
  };

  const syncLabels = () => {
    const label = effective() === 'dark' ? 'Switch to light mode' : 'Switch to dark mode';
    button.setAttribute('aria-label', label);
    button.title = label;
  };

  const applyTheme = (next) => {
    root.setAttribute('data-theme', next);
    try { localStorage.setItem(THEME_KEY, next); } catch (_) { /* ignore */ }
    syncLabels();
  };

  button.addEventListener('click', () => {
    const next = effective() === 'dark' ? 'light' : 'dark';
    const prefersReduced = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
    if (!prefersReduced && typeof document.startViewTransition === 'function') {
      document.startViewTransition(() => applyTheme(next));
    } else {
      applyTheme(next);
    }
  });

  const onSystemChange = () => { if (!root.getAttribute('data-theme')) syncLabels(); };
  if (systemDark.addEventListener) systemDark.addEventListener('change', onSystemChange);
  else if (systemDark.addListener) systemDark.addListener(onSystemChange);

  syncLabels();
})();

// ---------- lightweight conversion events ----------
document.querySelectorAll('a[href^="https://github.com/oliver-kriska/scribe"]').forEach(link => {
  link.addEventListener('click', () => window.plausible?.('GitHub Outbound', { props: { path: link.pathname } }));
});

// Pandoc wraps prose in the HTML source. Only preserve literal breaks in code.
function promptText(el) {
  return (el.matches('p') ? el.innerText : el.textContent).trim();
}

// Let phone readers send the guide or the full prompt to another device.
const copyPrompt = document.querySelector('[data-copy-target="code-agent"]');
if (copyPrompt) {
  const actions = document.createElement('div');
  actions.className = 'prompt-actions';
  const share = document.createElement('button');
  share.type = 'button';
  share.className = copyPrompt.className;
  share.dataset.share = 'prompt';
  share.setAttribute('aria-live', 'polite');
  share.textContent = navigator.share ? 'Share prompt' : 'Copy link';
  copyPrompt.before(actions);
  actions.append(copyPrompt, share);
}
document.querySelectorAll('[data-share]').forEach(btn => {
  const label = btn.textContent;
  let restore;
  btn.addEventListener('click', async () => {
    const url = 'https://getscribe.dev/setup';
    if (navigator.share) {
      const data = { title: 'Set up scribe', url };
      if (btn.dataset.share === 'prompt') data.text = promptText(document.getElementById('code-agent'));
      try { await navigator.share(data); return; }
      catch (e) { if (e.name === 'AbortError') return; }
    }
    try {
      await navigator.clipboard.writeText(url);
      btn.textContent = 'Link copied';
    } catch (_) {
      btn.textContent = 'Copy failed';
    }
    clearTimeout(restore);
    restore = setTimeout(() => { btn.textContent = label; }, 1600);
  });
});

// Count successful copies, not attempts or installations.
document.querySelectorAll('[data-copy-target]').forEach(btn => {
  const status = btn.querySelector('.command-chip-status') || btn;
  const label = status.textContent;
  let restore;
  btn.addEventListener('click', async () => {
    const id = btn.dataset.copyTarget;
    const el = document.getElementById(id);
    const text = promptText(el);
    let copied = false;
    try {
      await navigator.clipboard.writeText(text);
      copied = true;
    } catch (_) {
      window.getSelection().selectAllChildren(el);
    }
    status.textContent = copied ? 'Copied' : 'Selected';
    btn.classList.toggle('is-ok', copied);
    clearTimeout(restore);
    restore = setTimeout(() => { status.textContent = label; btn.classList.remove('is-ok'); }, 1600);
    if (!copied) return;
    if (/^brew install oliver-kriska\/scribe\/scribe$/m.test(text)) window.plausible?.('Brew Install Copy', { props: { source: id } });
    if (id === 'code-agent') window.plausible?.('Agent Setup Copy');
  });
});
