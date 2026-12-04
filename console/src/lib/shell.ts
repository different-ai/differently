import { client, entryPage, hasKey, mode, serverURL, session } from './connection';

/** Runs on every console page: sends people without a connection or session to sign in, and shows where the console points. */
export async function boot(): Promise<void> {
  const shell = document.getElementById('shell');
  const menu = document.getElementById('menu-toggle');
  const setMenu = (open: boolean) => {
    shell?.classList.toggle('open', open);
    menu?.setAttribute('aria-expanded', String(open));
  };
  menu?.addEventListener('click', () => setMenu(!shell?.classList.contains('open')));
  document.addEventListener('keydown', (event) => {
    if (event.key === 'Escape' && shell?.classList.contains('open')) {
      setMenu(false);
      menu?.focus();
    }
  });
  // The dimmed backdrop belongs to .shell itself, so a click on it closes the menu.
  shell?.addEventListener('click', (e) => { if (e.target === shell) setMenu(false); });
  const chip = document.getElementById('connection');
  const label = chip?.querySelector('span:last-child');
  if (mode === 'server') {
    const s = await session().catch(() => null);
    if (!s) { location.href = entryPage(); return; }
  } else if (!hasKey()) {
    location.href = entryPage();
    return;
  }
  try {
    const v = await client().version();
    chip?.classList.add('ok');
    if (label) label.textContent = mode === 'server' ? `Connected · ${v.version}` : `${new URL(serverURL()).host} · ${v.version}`;
  } catch {
    chip?.classList.add('bad');
    if (label) label.textContent = 'Server unreachable';
  }
}
