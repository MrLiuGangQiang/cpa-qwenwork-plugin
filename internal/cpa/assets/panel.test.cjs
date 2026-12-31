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
    buildAccountCard, buildAccountRow, renewalStatus, renewalCountdown, tickRenewals, toggleAutoRenew,
    applyRenewals, renderRenewalSwitch, updateServerClock, renewalNow,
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

// Exercise both actual view builders without a browser or external DOM library.
function mockNode(tag) {
  return {
    tag, dataset: {}, children: [], attributes: {}, listeners: {}, className: '',
    classList: { add() {}, toggle() {} },
    append(...nodes) { this.children.push(...nodes); },
    appendChild(node) { this.append(node); return node; },
    addEventListener(type, handler) { this.listeners[type] = handler; },
    setAttribute(key, value) { this.attributes[key] = value; },
    all() { return [this, ...this.children.flatMap(child => child.all())]; }
  };
}

test('card and list each show one renewal badge, with a countdown only for active OAuth', () => {
  const ui = panel();
  ui.document.createElement = mockNode;
  ui.document.createElementNS = (_, tag) => mockNode(tag);
  ui.document.createTextNode = text => Object.assign(mockNode('text'), { textContent: text });
  const account = { auth_index: 'a', kind: 'oauth', can_refresh: true, renewal_at: new Date(Date.now()+3600000).toISOString() };
  for (const build of [ui.buildAccountCard, ui.buildAccountRow]) {
    for (const [patch, label, color, active] of [
      [{}, '自动续期中', 'success', true],
      [{ renewal_error: '网络故障' }, '续期失败', 'warning', false],
      [{ needs_reauth: true }, '需重新授权', 'danger', false],
      [{ disabled: true }, '续期已暂停', 'neutral', false],
      [{ kind: 'local' }, '本机管理', 'neutral', false],
      [{ can_refresh: false }, '不支持续期', 'neutral', false]
    ]) {
      const nodes = build({ ...account, ...patch }).all();
      const line = nodes.find(node => node.className === 'renewal-line');
      assert.equal(line.tag, 'button');
      assert.equal(typeof line.listeners.click, 'function');
      assert.equal(nodes.filter(node => node.textContent === label).length, 1, label);
      assert.ok(line.all().some(node => node.className.includes('badge-' + color)));
      assert.equal(nodes.filter(node => node.className === 'renewal-countdown').length, Number(active));
    }
    ui.state.settings.auto_renew = false;
    assert.equal(build(account).all().some(node => node.textContent === '自动续期已关闭'), true);
    assert.ok(!build(account).all().some(node => node.className === 'renewal-countdown'));
    assert.equal(ui.evaluateAccountHealth({ ...account, token_expired:true }).label, '请手动刷新');
    assert.ok(ui.isIssueAccount({ ...account, token_expired:true }));
    assert.equal(ui.refreshTokenUsable(account), true);
    assert.match(ui.tokenExpiryText({ ...account, token_expired:true }), /手动刷新/);
    ui.state.settings.auto_renew = true;
  }
});

test('countdown uses CPA time, coalesces due checks and does not replace account data', async () => {
  const ui = panel();
  assert.equal(ui.renewalCountdown(90061000), '下次 1天 01:01:01');
  assert.equal(ui.renewalCountdown(121500), '下次 00:02:02');
  assert.equal(ui.renewalCountdown(100), '下次 00:00:01');
  assert.equal(ui.renewalCountdown(-1), '等待检查');
  const now = Date.parse('2035-02-03T01:00:00Z');
  ui.updateServerClock({server_time: new Date(now).toISOString()});
  assert.ok(Math.abs(ui.renewalNow() - now) < 1000);
  const clock = {dataset: {at: now + 3600000}};
  ui.document.querySelectorAll = () => [clock, clock];
  ui.document.querySelector = () => null;
  const quota = {credit_remaining: 550};
  const account = {auth_index: 'abc', kind: 'oauth', renewal_error:'old', quota, models:53};
  ui.state.dashboard = {accounts:[account]};
  ui.state.accounts = ui.state.dashboard.accounts;
  ui.state.selected.add('abc');
  const calls = [];
  const next = new Date(now+600000).toISOString();
  ui.stub(async url => {
    calls.push(url);
    return { accounts: [{auth_index:'abc',kind:'oauth',renewal_at:next,models:0,quota:null}] };
  });
  await ui.tickRenewals();
  assert.equal(clock.textContent, '下次 01:00:00');
  clock.dataset.at = now-100;
  ui.document.hidden = true;
  await ui.tickRenewals();
  ui.document.hidden = false;
  ui.state.page = 'usage';
  await ui.tickRenewals();
  ui.state.page = 'accounts';
  assert.equal(calls.length,0);
  await Promise.all([ui.tickRenewals(),ui.tickRenewals()]);
  await ui.tickRenewals();
  assert.equal(clock.textContent, '等待检查');
  assert.deepEqual(calls, ['/v0/management/plugins/cpa-qwenwork/dashboard?renewal_only=1']);
  assert.equal(account.renewal_at,next);
  assert.equal(account.renewal_error,undefined);
  assert.equal(account.models,53);
  assert.equal(account.quota,quota);
  assert.ok(ui.state.selected.has('abc'));
  ui.state.nextRenewalSync = 0;
  ui.stub(async () => { ui.state.dashboardSeq++; return {accounts:[{auth_index:'abc',kind:'oauth',renewal_at:'stale'}]}; });
  await ui.tickRenewals();
  assert.equal(account.renewal_at,next);
  ui.state.nextRenewalSync = 0;
  ui.stub(async () => {
    ui.state.accounts[0] = { ...account, renewal_at: 'newer' };
    return {accounts:[{auth_index:'abc',kind:'oauth',renewal_at:'stale'}]};
  });
  await ui.tickRenewals();
  assert.equal(ui.state.accounts[0].renewal_at,'newer');
});

test('renewal thumb stays inside its own track, separate from the remember-key switch', () => {
  const button = html.match(/<button[^>]*id="autoRenewSwitch"[^>]*>([\s\S]*?)<\/button>/)[1];
  assert.doesNotMatch(button, /class="switch-track"/);
  assert.match(button, /<span>自动续期<\/span>\s*<span class="renewal-track" aria-hidden="true">/);
  const track = html.match(/\.renewal-track\s*\{([^}]+)\}/)[1];
  const thumb = html.match(/\.renewal-track::after\s*\{([^}]+)\}/)[1];
  assert.match(track, /display:\s*inline-flex/);
  assert.doesNotMatch(thumb, /position:\s*(absolute|fixed)/);
  const px = (css, name) => Number(css.split(name + ':')[1].split('px')[0]);
  const travel = Number(html.match(/\.renewal-switch\[aria-checked="true"\] \.renewal-track::after\s*\{\s*transform:\s*translateX\((\d+)px\)/)[1]);
  const inset = px(track, 'padding');
  assert.ok(inset > 0 && travel > 0);
  assert.equal(px(thumb, 'height') + 2 * inset, px(track, 'height'));
  assert.equal(px(thumb, 'width') + travel + 2 * inset, px(track, 'width'));
});

test('global switch waits for CPA, patches only auto_renew and preserves state if save fails', async () => {
  const ui = panel(), button = mockNode('button');
  ui.document.getElementById = id => id === 'autoRenewSwitch' ? button : null;
  ui.window.setTimeout = cb => cb();
  ui.renderRenewalSwitch();
  assert.ok(button.disabled);
  ui.state.settings = { auto_renew:true, quota_refresh_minutes:15 };
  ui.state.dashboard = { settings:ui.state.settings };
  ui.stub(async () => { throw Error('no write access'); });
  await ui.toggleAutoRenew();
  assert.equal(button.attributes['aria-checked'],'true');
  assert.equal(button.disabled,false);
  const calls=[];
  let checks=0;
  ui.stub(async (url, opts) => {
    if(opts){calls.push([url,opts.method,JSON.parse(opts.body)]);return {};}
    assert.equal(url,'/v0/management/plugins/cpa-qwenwork/dashboard?renewal_only=1');
    assert.equal(button.disabled,true);
    if (++checks === 1) throw Object.assign(Error('reloading'), {status: 503});
    return {settings:{auto_renew: checks===2}};
  });
  await Promise.all([ui.toggleAutoRenew(),ui.toggleAutoRenew()]);
  assert.deepEqual(calls,[['/v0/management/plugins/cpa-qwenwork/config','PATCH',{auto_renew:false}]]);
  assert.equal(checks,3);
  assert.equal(ui.state.settings.auto_renew,false);
  assert.equal(ui.state.settings.quota_refresh_minutes,15);
  assert.equal(button.attributes['aria-checked'],'false');
  assert.equal(button.disabled,false);
  // A successful PATCH alone is not proof that the runtime reloaded it.
  ui.stub(async () => ({settings:{auto_renew:false}}));
  await ui.toggleAutoRenew();
  assert.equal(ui.state.settings.auto_renew,false);
  ui.stub(async () => ({settings:{auto_renew:true}}));
  await ui.toggleAutoRenew();
  assert.equal(ui.state.settings.auto_renew,true);
});
