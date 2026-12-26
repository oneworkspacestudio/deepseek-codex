'use strict';

const element = id => document.getElementById(id);
let setupToken = location.hash.startsWith('#setup/') ? location.hash.slice(7) : '';
if (setupToken) history.replaceState(null, '', location.pathname);
let session;
let bootstrap;
let latest;
let currentJob = '';
let stopPolling = false;
let pollPending = false;

function notice(message) {
  element('notice').textContent = message;
  element('notice').hidden = !message;
}

async function api(path, method = 'GET', data, extra = {}) {
  const headers = { ...extra };
  if (session) {
    headers['X-Workspace-Expected-Account'] = session.user.id;
    headers['X-CSRF-Token'] = session.csrf;
  }
  if (data !== undefined) headers['Content-Type'] = 'application/json';
  const response = await fetch(path, { method, headers, cache: 'no-store', redirect: 'error',
    body: data === undefined ? undefined : JSON.stringify(data) });
  const result = await response.json();
  if (!response.ok) {
    const error = new Error(result.error || 'The request failed.');
    error.status = response.status;
    throw error;
  }
  return result;
}

async function action(control, fn) {
  control.disabled = true;
  notice('');
  try { await fn(); } catch (error) { notice(error.message); }
  finally { control.disabled = false; if (latest) renderRuntime(latest); }
}

async function display() {
  bootstrap = await api('api/bootstrap');
  const workspace = element('workspace');
  if (bootstrap.workspace && /^https?:\/\//.test(bootstrap.workspace)) {
    workspace.href = bootstrap.workspace;
    workspace.hidden = false;
  }
  try { session = await api('api/me'); } catch (error) { if (error.status !== 401) throw error; }
  element('logout').hidden = !session;
  if (!session) {
    element('auth').hidden = false;
    element('oidc').hidden = !bootstrap.oidc;
    element('signin').hidden = bootstrap.oidc || (bootstrap.needsSetup && !setupToken);
    if (bootstrap.needsSetup) {
      element('auth-title').textContent = 'Set up your owner account';
      element('signin-button').textContent = 'Create owner account';
      element('auth-note').textContent = setupToken ? 'Choose an email and a password of at least 12 characters.' :
        'Open the local setup link from the My Agent executable or its setup-link command.';
      element('signin').elements.password.autocomplete = 'new-password';
      element('signin').elements.password.minLength = 12;
    }
    return;
  }
  if (session.user.role !== 'owner') {
    notice('The Workspace owner can manage this host.');
    return;
  }
  element('auth').hidden = true;
  element('board').hidden = false;
  if (bootstrap.oidc) element('proof-caption').firstChild.textContent = 'Windows provider authorization code ';
  await refresh();
  await audit();
  setInterval(refresh, 1800);
}

element('signin').addEventListener('submit', event => {
  event.preventDefault();
  const form = event.currentTarget;
  action(element('signin-button'), async () => {
    const fields = new FormData(form);
    await api(bootstrap.needsSetup ? 'api/setup' : 'api/login', 'POST',
      { email: fields.get('email'), password: fields.get('password') }, setupToken ? { 'X-Setup-Token': setupToken } : {});
    setupToken = '';
    form.reset();
    location.reload();
  });
});

element('logout').addEventListener('click', async () => {
  try {
    const response = await fetch('auth/logout', {method:'POST', headers:{'X-CSRF-Token':session.csrf}, redirect:'follow'});
    if (!response.ok) throw new Error('Could not sign out.');
    location.reload();
  } catch (error) { notice(error.message); }
});

function renderRuntime(state) {
  const active = state.job?.state === 'running';
  const running = state.worker.running;
  const installed = state.state !== 'not-installed' && state.state !== 'install';
  for (const button of element('lifecycle').querySelectorAll('button')) {
    const kind = button.dataset.action;
    button.hidden = kind === 'install' ? installed : kind === 'start' ? running : !running;
    button.disabled = active || (kind === 'start' && !installed);
  }
  const states = { 'not-installed':'Not installed', stopped:'Stopped', running:'Ready', install:'Installing',
    startup:'Starting', start:'Starting', stop:'Stopping', restart:'Restarting' };
  element('agent-status').textContent = states[state.state] || 'Unavailable';
  element('runtime-note').textContent = state.job?.detail || (state.worker.active ? 'An inference task is running.' :
    active ? 'Windows is applying the requested change.' : '');
  element('task').querySelector('[type=submit]').disabled = !running || !state.providerConfigured || !!state.worker.active;
  element('sample').disabled = element('task').querySelector('[type=submit]').disabled;
}

async function refresh() {
  if (pollPending || stopPolling) return;
  pollPending = true;
  try {
    const state = await api('api/v1/status');
    element('management-status').textContent = 'Available';
    if (state.worker.active && !currentJob) currentJob = state.worker.active;
    if (currentJob) await readJob();
    if (latest?.job?.state === 'running' && state.job?.state !== 'running') await audit();
    if (!latest) {
      const form = element('provider');
      if (state.dailyRequests) form.elements.limit.value = state.dailyRequests;
      if (state.selectedModel) form.elements.model.add(new Option(state.selectedModel, state.selectedModel, true, true));
    }
    latest = state;
    element('mode').textContent = state.managed ? 'Managed by Workspace' : 'Standalone';
    element('version').textContent = 'My Agent ' + state.version + ' · Codex ' + state.pinned;
    element('provider-status').textContent = state.providerConfigured ? (state.selectedModel || 'Configured') : 'Needs setup';
    element('usage').textContent = state.requestsToday + ' requests reserved today. ' +
      (state.providerCheck === 'untested' ? 'Test connection after saving.' : state.providerCheck);
    element('project').textContent = state.project;
    renderRuntime(state);
  } catch (error) {
    if (error.status === 401 || error.status === 409) {
      notice('Your dashboard session ended. Sign in again to manage the running agent.');
      element('board').hidden = true;
      element('logout').hidden = true;
      element('auth').hidden = false;
      element('oidc').hidden = !bootstrap.oidc;
      element('signin').hidden = bootstrap.oidc;
      session = undefined;
      stopPolling = true;
    } else {
      element('management-status').textContent = 'Unavailable';
      notice(error.message);
    }
  } finally { pollPending = false; }
}

element('lifecycle').addEventListener('click', event => {
  const button = event.target.closest('button[data-action]');
  if (!button) return;
  const kind = button.dataset.action;
  if ((kind === 'stop' || kind === 'restart') && !confirm('This interrupts any active task. Continue?')) return;
  action(button, async () => { await api('api/v1/runtime/' + kind, 'POST'); await refresh(); });
});

element('models').addEventListener('click', event => action(event.currentTarget, async () => {
  const form = element('provider');
  const models = await api('api/v1/provider/models', 'POST', {key:form.elements.key.value.trim()});
  const selection = form.elements.model.value;
  form.elements.model.replaceChildren(...models.map(model => new Option(model, model, false, model === selection)));
  notice('DeepSeek returned ' + models.length + ' available model IDs.');
}));

element('provider').addEventListener('submit', event => {
  event.preventDefault();
  const form = event.currentTarget;
  action(event.submitter, async () => {
    try {
      await api('api/v1/provider', 'PUT', {key:form.elements.key.value.trim(), model:form.elements.model.value,
        dailyRequests:Number(form.elements.limit.value), proof:form.elements.proof.value});
      form.elements.key.value = '';
      notice('DeepSeek settings saved for this Windows user.');
      await refresh();
      await audit();
    } finally { form.elements.proof.value = ''; }
  });
});

element('clear-key').addEventListener('click', event => {
  if (!confirm('Remove the saved DeepSeek key?')) return;
  action(event.currentTarget, async () => {
    const form = element('provider');
    try {
      await api('api/v1/provider', 'PUT', {clear:true, proof:form.elements.proof.value});
      form.elements.key.value = '';
      await refresh();
      await audit();
    } finally { form.elements.proof.value = ''; }
  });
});

async function submitTask(prompt, file) {
  if (!element('task').elements.consent.checked) throw new Error('Confirm consent to send this task to DeepSeek.');
  const job = await api('api/v1/tasks', 'POST', {prompt, file, consent:true});
  currentJob = job.id;
  element('output').hidden = true;
  element('task-status').textContent = 'Running…';
  await refresh();
  await audit();
}

element('task').addEventListener('submit', event => {
  event.preventDefault();
  const values = new FormData(event.currentTarget);
  action(event.submitter, () => submitTask(values.get('prompt'), values.get('file').trim()));
});
element('sample').addEventListener('click', event =>
  action(event.currentTarget, () => submitTask('Reply with only this phrase: My Agent inference is working.', '')));
element('cancel').addEventListener('click', event => action(event.currentTarget,
  async () => { if (currentJob) await api('api/v1/jobs/' + currentJob + '/cancel', 'POST'); }));

async function readJob() {
  let job;
  try { job = await api('api/v1/jobs/' + currentJob); }
  catch (error) {
    if (error.status !== 404 && error.status !== 503) throw error;
    currentJob = '';
    element('cancel').hidden = true;
    element('task-status').textContent = 'This result is no longer available.';
    return;
  }
  element('cancel').hidden = job.state !== 'running';
  element('output').hidden = !job.output;
  element('output').textContent = job.output || '';
  let summary = job.detail || (job.state === 'running' ? 'Running…' : job.state === 'completed' ? 'Completed.' : job.state);
  if (job.usage.input || job.usage.output) summary += ' ' + job.usage.input + ' input / ' + job.usage.output + ' output tokens.';
  element('task-status').textContent = summary;
  if (job.state !== 'running') currentJob = '';
}

async function audit() {
  const items = await api('api/v1/audit');
  element('audit').replaceChildren(...(items.length ? items : [{action:'No recent activity.'}]).map(entry => {
    const item = document.createElement('li');
    item.textContent = entry.at ? new Date(entry.at).toLocaleString() + ' · ' + entry.action.replace('myagent.', '').replaceAll('.', ' ') : entry.action;
    return item;
  }));
}

display().catch(error => notice(error.message));
