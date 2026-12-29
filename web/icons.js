// Small inline icon set (24x24, stroke based).
const P = {
  home: 'M3 11.5 12 4l9 7.5M5.5 10v10h13V10',
  bolt: 'M13 3 6 13.5h5L10 21l8-11h-5.5z',
  receipt: 'M6 3h12v18l-3-2-3 2-3-2-3 2zM9 8h6M9 12h6',
  users: 'M16 20v-1.5a3.5 3.5 0 0 0-3.5-3.5h-5A3.5 3.5 0 0 0 4 18.5V20M10 11.5a3.5 3.5 0 1 0 0-7 3.5 3.5 0 0 0 0 7M20 20v-1.5a3.5 3.5 0 0 0-2.5-3.3M15.5 4.7a3.5 3.5 0 0 1 0 6.6',
  settings: 'M3 7h3m5 0h10M3 17h10m5 0h3M6 7a2.5 2.5 0 1 0 5 0a2.5 2.5 0 1 0-5 0M13 17a2.5 2.5 0 1 0 5 0a2.5 2.5 0 1 0-5 0',
  email: 'M3.5 6h17v12h-17zM3.5 7l8.5 6.5L20.5 7',
  warn: 'M12 4 2.8 19.5h18.4zM12 10v4.5M12 17v.5',
  check: 'M5 12.5 10 17.5 19 7',
  download: 'M12 4v11M7.5 11 12 15.5 16.5 11M5 20h14',
  plus: 'M12 5v14M5 12h14',
  next: 'M9 5l7 7-7 7',
  filter: 'M3 5h18l-7 8v6l-4 2v-8z',
  card: 'M3 5h18v14H3zM3 10h18M6 15h4',
  empty: 'M4 13 6.5 5h11L20 13v6H4zM4 13h5l1 2.5h4l1-2.5h5',
  webhook: 'M9 14l6-5M10 8l3-3a4 4 0 0 1 6 6l-3 3M14 16l-3 3a4 4 0 0 1-6-6l3-3',
  back: 'M15 5 8 12l7 7',
  more: 'M5 12h.01M12 12h.01M19 12h.01',
};
export function icon(name, size = 22) {
  const s = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  s.setAttribute('viewBox', '0 0 24 24');
  s.setAttribute('width', size);
  s.setAttribute('height', size);
  s.setAttribute('fill', 'none');
  s.setAttribute('stroke', 'currentColor');
  s.setAttribute('stroke-width', '1.8');
  s.setAttribute('stroke-linecap', 'round');
  s.setAttribute('stroke-linejoin', 'round');
  s.setAttribute('aria-hidden', 'true');
  const p = document.createElementNS('http://www.w3.org/2000/svg', 'path');
  p.setAttribute('d', P[name] || P.bolt);
  s.append(p);
  return s;
}
export const logo = () => {
  const s = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  s.setAttribute('viewBox', '0 0 24 24');
  s.setAttribute('width', 28);
  s.setAttribute('height', 28);
  s.setAttribute('class', 'logo');
  s.setAttribute('aria-hidden', 'true');
  const r = document.createElementNS('http://www.w3.org/2000/svg', 'rect');
  for (const [k, v] of [['width', 24], ['height', 24], ['rx', 6], ['class', 'logobg']]) r.setAttribute(k, v);
  const p = document.createElementNS('http://www.w3.org/2000/svg', 'path');
  p.setAttribute('d', 'M13.2 3.5 6.5 13h4.3l-1 7.5 7.7-10.2h-4.6z');
  p.setAttribute('fill', 'var(--on-primary)');
  s.append(r, p);
  return s;
};
