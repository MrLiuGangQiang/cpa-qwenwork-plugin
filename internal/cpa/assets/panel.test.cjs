// Run with node --test internal/cpa/assets/panel.test.cjs. No browser, network or npm packages.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const html = fs.readFileSync(path.join(__dirname, 'panel.html'), 'utf8');
const script = html.match(/<script>([\s\S]*?)<\/script>/)[1];
function panel() {
  const ctx = { window: {}, document: { hidden: false } };
  const hook = `Object.assign(globalThis, { state, aggregateUsage, lowBalance, filteredAccounts,
    creditSummaryForAccount, expiringBuckets, evaluateAccountHealth, refreshOne, scheduleQuotaRefresh, saveSettings,
    isIssueAccount, renewalText, refreshTokenUsable, tokenExpiryText,
    stub(fetch, load) {
      apiFetch = fetch; loadDashboard = load; renderAll = renderAccounts = showToast = setButtonBusy = () => {};
      visibleModals = () => [];
    }
  });`;
  vm.runInNewContext(script.replace('    init();', hook), ctx);
  return ctx;
}

test('all static bindings exist and tab buttons point to one section each', () => {
  const ids = Array.from(html.matchAll(/\bid="([^"]+)"/g), m => m[1]);
  assert.equal(new Set(ids).size, ids.length);
  for (const [,id] of script.matchAll(/byId\("([^"]+)"\)/g)) assert.ok(ids.includes(id), id);
  for (const tab of ['accounts', 'usage', 'settings', 'audit']) {
    assert.equal(html.split(`data-page="${tab}"`).length, 2);
    assert.equal(html.split(`data-panel="${tab}"`).length, 2);
  }
});

test('alerts distinguish expiry from resets and ignore missing or disabled balances', () => {
  const ui = panel();
  const soon = new Date(Date.now() + 86400000).toISOString();
  const account = { auth_index: 'a', quota: { credit_remaining: 10, credit_total: 100, monthly: 6,
    monthly_reset_at: soon, daily: 3, daily_expires_at: soon, longterm: 1, longterm_expires_at: '2001-12-29' } };
  ui.state.accounts = [account, { ...account, disabled: true }, { auth_index: 'b', quota: {} }];
  assert.equal(ui.creditSummaryForAccount(account).expiring, 3);
  assert.equal(ui.expiringBuckets(account).length, 2);
  assert.equal(ui.evaluateAccountHealth(account).label, '额度偏低');
  for (const name of ['low', 'soon']) {
    ui.state.filter = name;
    assert.equal(ui.filteredAccounts().length, 1);
    assert.equal(ui.filteredAccounts()[0], account);
  }
  ui.state.settings.low_credit_percent = 5;
  assert.equal(ui.lowBalance(account), false);
  account.quota.credit_remaining = 0;
  assert.equal(ui.lowBalance(account), true);
});

test('single-account refresh preserves filters, other rows and selection, ignores superseded responses', async () => {
  const ui = panel();
  const a = { auth_index: 'A + B' }, b = { auth_index: 'B' };
  const next = { ...a, label: 'new' };
  ui.state.dashboard = { accounts: [a,b] };
  ui.state.accounts = ui.state.dashboard.accounts;
  ui.state.filter = 'low';
  ui.state.selected.add('B');
  const calls = [];
  ui.stub(async url => { calls.push(url); return { accounts: [next] }; });
  await Promise.all([ui.refreshOne(a),ui.refreshOne(a)]);
  assert.deepEqual(calls, ['/v0/management/plugins/cpa-qwenwork/dashboard?auth_index=A%20%2B%20B']);
  assert.equal(ui.state.accounts[0], next);
  assert.equal(ui.state.accounts[1], b);
  assert.equal(ui.state.filter, 'low');
  assert.ok(ui.state.selected.has('B'));
  ui.stub(async () => { ui.state.dashboardSeq++; return { accounts: [a] }; });
  await ui.refreshOne(next);
  assert.equal(ui.state.accounts[0], next);
  assert.equal(ui.state.refreshing.size, 0);
});

test('periodic quota checks are opt-in, non-overlapping and paused while hidden', async () => {
  const ui = panel();
  let timer, interval, fetched = 0;
  ui.window.setTimeout = (fn, ms) => { timer = fn; interval = ms; };
  ui.window.clearTimeout = () => { timer = undefined; };
  ui.stub(null, async () => { fetched++; });
  ui.scheduleQuotaRefresh();
  assert.equal(timer, undefined);
  ui.state.settings.quota_refresh_minutes = 15;
  ui.scheduleQuotaRefresh();
  assert.equal(interval, 900000);
  ui.document.hidden = true;
  await timer();
  ui.document.hidden = false;
  ui.state.dashboardBusy++;
  await timer();
  assert.equal(fetched, 0);
  ui.state.dashboardBusy--;
  await timer();
  assert.equal(fetched, 1);
});

test('reports aggregate across calendar boundaries without summing repeated balance snapshots', () => {
  const ui = panel();
  const stats = { requests: 2, failed: 1, limited: 1, reported: 1, tokens: 9 };
  const row = balance => ({ accounts: { a: stats }, models: { flash: stats },
    credits: { a: { balance, comparisons: 1, decrease: 3 } } });
  const summary = ui.aggregateUsage({ today: '2027-01-01', days: {
    '2026-12-29': row(21), '2026-12-30': row(18), '2027-01-01': row(15)
  } }, 3);
  assert.equal(summary.days.length, 3);
  assert.equal(summary.days[1].sums.requests, 0);
  assert.equal(summary.accounts.get('a').balance, 15);
  assert.equal(summary.overall.decrease, 6);
  assert.equal(summary.overall.requests, 4);
  assert.equal(summary.overall.limited, 2);
  assert.equal(summary.models.get('flash').tokens, 18);
});

test('settings save patches only editable fields and does not commit UI state on error', async () => {
  const ui = panel();
  ui.state.dashboard = { settings: {} };
  const nodes = { settingsForm: { dataset: { dirty: '1' }, querySelectorAll: () => [] }, settingsInfo: {}, saveSettings: {} };
  ui.document.getElementById = id => nodes[id];
  ui.window.clearTimeout = () => {};
  const input = { model_prefix: 'work', default_model: 'flash', model_exclusions: 'pro,glm-*', quota_refresh_minutes: '0', account_scheduler: 'credits' };
  ui.FormData = class { constructor() { return Object.entries(input); } };
  const event = { preventDefault() {} };
  ui.stub(async () => { throw new Error('mock rejected'); });
  await ui.saveSettings(event);
  assert.match(nodes.settingsInfo.textContent, /mock rejected/);
  assert.equal(ui.state.settings.account_scheduler, undefined);
  assert.equal(nodes.settingsForm.dataset.dirty, '1');
  const calls = [];
  ui.stub(async (url, options) => { calls.push([url, options.method, JSON.parse(options.body)]); });
  await ui.saveSettings(event);
  assert.deepEqual(calls, [['/v0/management/plugins/cpa-qwenwork/config', 'PATCH', input]]);
  assert.equal(ui.state.settings.account_scheduler, 'credits');
  input.default_model = 'work/default';
  await ui.saveSettings(event);
  assert.equal(calls.length, 1);
});

test('OAuth renewal state is independent of panel polling and distinguishes reauthorization from an outage', () => {
  const ui = panel();
  const account = { kind: 'oauth', can_refresh: true, renewal_at: '2030-01-01T00:00:00Z' };
  assert.equal(ui.refreshTokenUsable(account), true); // Some grants omit refresh_token_expires_at.
  assert.match(ui.renewalText(account), /CPA 后台/);
  assert.equal(ui.isIssueAccount(account), false);
  const warning = { ...account, renewal_error: '暂时无法连接' };
  assert.equal(ui.evaluateAccountHealth(warning).label, '续期失败');
  assert.equal(ui.tokenExpiryText(warning), warning.renewal_error);
  assert.ok(ui.isIssueAccount(warning));
  const expired = { ...warning, needs_reauth: true, refresh_expires_at: '2099-12-31T00:00:00Z' };
  assert.equal(ui.evaluateAccountHealth(expired).label, '需重新授权');
  assert.equal(ui.refreshTokenUsable(expired), false);
  assert.match(ui.renewalText(expired), /重新授权/);
  assert.ok(ui.isIssueAccount(expired));
  assert.equal(ui.isIssueAccount({ ...expired, disabled: true }), false);
  assert.match(ui.renewalText({ ...account, disabled: true }), /暂停/);
  assert.match(ui.renewalText({ ...account, kind: 'local' }), /本机客户端/);
  assert.equal(ui.refreshTokenUsable({ ...account, kind: 'local' }), false);
});
