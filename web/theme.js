'use strict';
// Theme: follow the system, or the user's choice (Light or Dark) kept in
// this browser. Loaded in <head> so the page never flashes the wrong theme.
(() => {
  const KEY = 'speakeasy.theme';
  const root = document.documentElement;
  const get = () => { try { return localStorage.getItem(KEY) || 'system'; } catch { return 'system'; } };
  const dark = () => root.dataset.theme === 'dark' || (root.dataset.theme !== 'light' && matchMedia('(prefers-color-scheme: dark)').matches);
  const apply = (t) => {
    if (t === 'system') delete root.dataset.theme; else root.dataset.theme = t;
    const m = document.querySelector('meta[name=theme-color]');
    if (m) m.content = dark() ? '#121214' : '#f7f6f2';
    for (const b of document.querySelectorAll('.theme-btn')) {
      const v = b.querySelector('.t-val');
      if (v) v.textContent = { system: 'System', light: 'Light', dark: 'Dark' }[t];
      b.setAttribute('aria-label', `Theme: ${v ? v.textContent : t}. Change theme`);
    }
  };
  apply(get());
  matchMedia('(prefers-color-scheme: dark)').addEventListener('change', () => apply(get()));
  document.addEventListener('DOMContentLoaded', () => {
    apply(get());
    for (const b of document.querySelectorAll('.theme-btn')) {
      b.onclick = () => {
        const next = { system: 'light', light: 'dark', dark: 'system' }[get()];
        try { localStorage.setItem(KEY, next); } catch {}
        apply(next);
      };
    }
  });
})();
