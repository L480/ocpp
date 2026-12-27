// Decides whether an asynchronous redraw may still touch the page. Pure: the DOM check is injected.
// A ticket is taken before the request starts and checked directly before the DOM changes.
export function createGuard(editing = () => false) {
  let route = 0;
  const latest = new Map(); // region key -> newest ticket number
  let dirty = false; // the user changed a field of the current page
  const pending = new Map(); // region key -> newest redraw of the user that is still on its way: a background refresh must not overtake it
  return {
    newRoute() { route++; latest.clear(); pending.clear(); dirty = false; return route; },
    route: () => route,
    touch() { dirty = true; },
    isDirty: () => dirty,
    // user: the redraw answers an action of the user (always allowed); otherwise it is a background refresh
    // rt: the route the caller belongs to. A late call of a page the user already left must not disturb the new page.
    begin(user = false, key = 'page', rt = route) {
      const k = rt + ':' + key;
      if (!user && pending.has(k)) return { route: rt, key: k, seq: 0, user, dead: true }; // it would paint what the action already changed
      const seq = (latest.get(k) || 0) + 1;
      latest.set(k, seq);
      if (user) pending.set(k, seq);
      return { route: rt, key: k, seq, user };
    },
    // a redraw that fails before it paints must not hold back the refreshes
    end(t) { if (pending.get(t.key) === t.seq) pending.delete(t.key); },
    ok(t) {
      if (t.dead) return false;
      if (t.route !== route || latest.get(t.key) !== t.seq) return false; // left the page, or a newer redraw started
      return t.user || !(dirty || editing());
    },
    // runs fn if the ticket is still valid; a redraw for the user shows the server state, so edits are no longer pending
    paint(t, fn) {
      const ok = this.ok(t);
      this.end(t);
      if (!ok) return false;
      fn();
      if (t.user) dirty = false;
      return true;
    },
  };
}
