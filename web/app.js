(() => {
  const EVENT_TYPES = [
    'step_started', 'request', 'response', 'var_set', 'assert',
    'step_paused', 'step_done', 'persisted', 'vars_save_skipped', 'run_done',
  ];

  const MAX_LOG_LINES = 5000;
  const GLOBAL_EVENT_TYPES = new Set(['persisted', 'vars_save_skipped', 'run_done']);

  const state = {
    viewToken: 0,
    scenarios: [],
    current: null,
    currentName: null,
    activeTab: 'run',
    run: null,
    eventSource: null,
    logs: { list: [], active: null, text: '', token: 0 },
    import: { roles: {}, fields: [], yaml: '', token: 0 },
    editor: null,
    dragVarIndex: null,
    editorDragIndex: null,
  };

  const HIGHLIGHT_RE = /("(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')|((?<!:)\/\/[^\n]*)|\$\{[^}]*\}|\b(if|else|assert|break|fail|exists|contains|matches|true|false|STATUS|OUT|EXIT|HEADER)\b|\b([A-Z][A-Z0-9_]*)(?=\s*=(?!=))|\b([A-Za-z_][A-Za-z0-9_]*)(?=\s*\()|\b(curl|jq)\b/g;

  const YAML_HIGHLIGHT_RE = /("(?:\\.|[^"\\])*"|'(?:''|[^'])*')|((?:^|[ \t])#[^\n]*)|(\$\{[^}]*\})|(^[ \t]*[A-Za-z0-9_.-]+(?=\s*:))|\b(true|false|null)\b/gm;

  const DEFAULT_SCENARIO_YAML = `vars:
  API_URL: http://127.0.0.1:8080   # адрес API

steps:
  first:
    script: |
      echo "hello"
`;

  const byId = (id) => document.getElementById(id);

  function esc(value) {
    return String(value ?? '')
      .replaceAll('&', '&amp;')
      .replaceAll('<', '&lt;')
      .replaceAll('>', '&gt;')
      .replaceAll('"', '&quot;');
  }

  let confirmResolver = null;
  let toastTimer = null;

  function askConfirm(title, message) {
    if (confirmResolver) {
      closeConfirm(false);
    }
    byId('confirm-title').textContent = title;
    byId('confirm-message').textContent = message;
    byId('confirm-modal').classList.remove('d-none');
    byId('confirm-cancel').focus();
    return new Promise((resolve) => { confirmResolver = resolve; });
  }

  function closeConfirm(result) {
    byId('confirm-modal').classList.add('d-none');
    const resolve = confirmResolver;
    confirmResolver = null;
    if (resolve) resolve(result);
  }

  function scriptUsesVar(script, name) {
    if (!name) return false;
    const escaped = name.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
    return new RegExp('\\$\\{[^}]*\\b' + escaped + '\\b').test(script || '');
  }

  function findVarUsage(name) {
    const steps = (state.current && state.current.steps) || [];
    return steps.filter((step) => scriptUsesVar(step.script, name)).map((step) => step.name);
  }
  function toast(message, ok = false) {
    const node = byId('toast');
    node.textContent = message;
    node.className = 'alert py-1 px-3 mb-0 ' + (ok ? 'alert-success' : 'alert-danger');
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(() => node.classList.add('d-none'), 4500);
  }

  async function api(method, path, body) {
    const opts = { method, headers: {} };
    if (body !== undefined) {
      opts.headers['Content-Type'] = 'application/json';
      opts.body = JSON.stringify(body);
    }
    let resp;
    try {
      resp = await fetch(path, opts);
    } catch (err) {
      throw new Error('Сеть: ' + err.message);
    }
    const text = await resp.text();
    let data = null;
    try { data = text ? JSON.parse(text) : null; } catch (_) { data = null; }
    if (!resp.ok) {
      let msg = (data && data.error) || (resp.status + ' ' + resp.statusText);
      if (data && Array.isArray(data.errors) && data.errors.length) {
        msg += ': ' + data.errors.join('; ');
      }
      throw new Error(msg);
    }
    return data;
  }

  async function fetchText(path) {
    let resp;
    try {
      resp = await fetch(path);
    } catch (err) {
      throw new Error('Сеть: ' + err.message);
    }
    const text = await resp.text();
    if (!resp.ok) {
      let msg = resp.status + ' ' + resp.statusText;
      try {
        const data = JSON.parse(text);
        if (data.error) msg = data.error;
      } catch (
        _
      ) {
        msg = resp.status + ' ' + resp.statusText;
      }
      throw new Error(msg);
    }
    return text;
  }

  async function loadScenarios(selectFirst = false) {
    try {
      const data = await api('GET', '/api/scenarios');
      state.scenarios = data.scenarios || [];
    } catch (err) {
      toast(err.message);
      state.scenarios = [];
    }
    if (state.currentName && !state.scenarios.some((item) => item.name === state.currentName)) {
      state.currentName = null;
      state.current = null;
      closeEventSource();
      byId('view-scenario').classList.add('d-none');
      byId('vars-form').innerHTML = '';
      byId('timeline').innerHTML = '';
    }
    renderScenarioList();
    if (selectFirst && !state.currentName && state.scenarios.length) {
      await selectScenario(state.scenarios[0].name);
    }
    const empty = state.scenarios.length === 0;
    byId('scenario-empty').classList.toggle('d-none', !empty);
    byId('main-empty').classList.toggle('d-none', !(empty && !state.currentName));
  }

  function renderScenarioList() {
    const list = byId('scenario-list');
    list.innerHTML = '';
    for (const item of state.scenarios) {
      const li = document.createElement('button');
      li.type = 'button';
      li.className = 'list-group-item list-group-item-action d-flex justify-content-between align-items-center py-2';
      li.dataset.scenario = item.name;
      li.innerHTML = '<span class="text-truncate">' + esc(item.name) + '</span>' +
        (item.errors && item.errors.length ? '<span class="badge text-bg-danger" title="' + esc(item.errors.join('\n')) + '">!</span>' : '');
      if (item.name === state.currentName) li.classList.add('active');
      li.addEventListener('click', () => selectScenario(item.name));
      list.appendChild(li);
    }
  }

  async function selectScenario(name) {
    state.viewToken += 1;
    state.currentName = name;
    state.activeTab = 'run';
    closeEventSource();
    state.run = null;
    state.logs = { list: [], active: null, text: '', token: 0 };
    state.editor = null;
    byId('editor-steps').innerHTML = '';
    byId('add-var-panel').classList.add('d-none');
    byId('log-list').innerHTML = '';
    byId('log-title').textContent = '';
    byId('log-timeline').innerHTML = '';
    byId('log-raw').textContent = '';
    byId('log-raw-toggle').checked = false;
    byId('view-import').classList.add('d-none');
    byId('view-new').classList.add('d-none');
    byId('view-scenario').classList.remove('d-none');
    byId('main-empty').classList.add('d-none');
    renderScenarioList();
    switchTab('run');
    await loadScenarioDetail();
    clearRunUI();
  }

  async function loadScenarioDetail() {
    const name = state.currentName;
    const token = state.viewToken;
    let detail;
    try {
      detail = await api('GET', '/api/scenarios/' + encodeURIComponent(name));
    } catch (err) {
      if (name !== state.currentName || token !== state.viewToken) return;
      toast(err.message);
      state.current = null;
      byId('scenario-name').textContent = '';
      byId('scenario-errors').classList.add('d-none');
      byId('vars-form').innerHTML = '';
      byId('view-scenario').classList.add('d-none');
      return;
    }
    if (name !== state.currentName || token !== state.viewToken) return;
    state.current = detail;
    renderScenarioHeader();
    renderStartStepOptions();
    renderVarsForm();
  }

  function renderScenarioHeader() {
    byId('scenario-name').textContent = state.current.name;
    const errors = state.current.errors || [];
    const box = byId('scenario-errors');
    if (errors.length) {
      box.innerHTML = '<div>Ошибки валидации:</div><ul>' +
        errors.map((e) => '<li>' + esc(e) + '</li>').join('') + '</ul>';
      box.classList.remove('d-none');
    } else {
      box.classList.add('d-none');
      box.innerHTML = '';
    }
  }

  function renderStartStepOptions() {
    const select = byId('run-start-step');
    const previous = select.value;
    select.innerHTML = '';
    const first = document.createElement('option');
    first.value = '';
    first.textContent = 'С начала';
    select.appendChild(first);
    for (const step of (state.current && state.current.steps) || []) {
      const opt = document.createElement('option');
      opt.value = step.name;
      opt.textContent = step.name;
      select.appendChild(opt);
    }
    if (previous && Array.from(select.options).some((opt) => opt.value === previous)) {
      select.value = previous;
    }
  }

  function renderVarsForm() {
    const form = byId('vars-form');
    form.innerHTML = '';
    const vars = state.current.vars || [];
    for (let idx = 0; idx < vars.length; idx += 1) {
      const v = vars[idx];
      const col = document.createElement('div');
      col.className = 'col-12 vars-item';
      col.addEventListener('dragover', (ev) => {
        if (state.dragVarIndex === null || state.dragVarIndex === idx) return;
        ev.preventDefault();
        ev.dataTransfer.dropEffect = 'move';
        clearDragClasses();
        col.classList.add('drag-over');
      });
      col.addEventListener('dragleave', () => col.classList.remove('drag-over'));
      col.addEventListener('drop', (ev) => {
        ev.preventDefault();
        const from = state.dragVarIndex;
        state.dragVarIndex = null;
        clearDragClasses();
        if (from === null || from === idx) return;
        reorderVars(from, idx);
      });

      if (v.separator) {
        const sep = document.createElement('div');
        sep.className = 'vars-separator d-flex align-items-center gap-2';
        sep.dataset.separatorLine = v.line;
        sep.appendChild(createDragHandle(idx, col));
        const left = document.createElement('hr');
        left.className = 'flex-grow-1 my-1';
        sep.appendChild(left);
        if (v.label) {
          const label = document.createElement('span');
          label.className = 'vars-separator-label small text-secondary';
          label.textContent = v.label;
          sep.appendChild(label);
          const right = document.createElement('hr');
          right.className = 'flex-grow-1 my-1';
          sep.appendChild(right);
        }
        const delBtn = document.createElement('button');
        delBtn.type = 'button';
        delBtn.className = 'btn btn-outline-danger btn-sm py-0 px-2';
        delBtn.textContent = '×';
        delBtn.title = 'Убрать разделитель';
        delBtn.addEventListener('click', () => deleteSeparator(v.line));
        sep.appendChild(delBtn);
        col.appendChild(sep);
        form.appendChild(col);
        continue;
      }

      const field = document.createElement('div');
      field.className = 'card field';
      field.dataset.var = v.name;
      const cardBody = document.createElement('div');
      cardBody.className = 'card-body p-2 d-flex flex-column flex-md-row align-items-md-center gap-2';
      cardBody.appendChild(createDragHandle(idx, col));

      const labelWrap = document.createElement('div');
      labelWrap.className = 'var-label';
      const label = document.createElement('label');
      label.className = 'form-label small fw-semibold mb-0 d-block';
      label.htmlFor = 'var-' + v.name;
      label.innerHTML = '<span class="font-monospace d-block">' + esc(v.name) + '</span>' +
        (v.comment ? '<span class="text-secondary fw-normal small d-block">' + esc(v.comment) + '</span>' : '');
      labelWrap.appendChild(label);
      cardBody.appendChild(labelWrap);

      const control = document.createElement('div');
      control.className = 'd-flex align-items-center gap-2 flex-grow-1';

      let input;
      if (v.form_type === 'select') {
        input = document.createElement('select');
        input.className = 'form-select form-select-sm font-monospace flex-grow-1';
        for (const option of v.options || []) {
          const opt = document.createElement('option');
          opt.value = option;
          opt.textContent = option;
          if (option === v.value) opt.selected = true;
          input.appendChild(opt);
        }
      } else if (v.form_type === 'checkbox') {
        input = document.createElement('input');
        input.type = 'checkbox';
        input.className = 'form-check-input mt-0';
        input.checked = v.value === 'true' || v.value === '1';
      } else {
        input = document.createElement('input');
        input.type = v.form_type === 'number' ? 'number' : 'text';
        input.className = 'form-control form-control-sm font-monospace flex-grow-1';
        input.value = v.value;
        if (v.form_type === 'number') input.step = 'any';
      }
      input.id = 'var-' + v.name;
      input.dataset.var = v.name;
      input.dataset.formType = v.form_type;
      control.appendChild(input);

      if (v.generator) {
        const btn = document.createElement('button');
        btn.type = 'button';
        btn.className = 'btn btn-outline-secondary btn-sm';
        btn.textContent = '↻';
        btn.title = 'Перегенерировать';
        btn.dataset.regen = v.name;
        btn.addEventListener('click', () => regenerateVar(v.name));
        control.appendChild(btn);
      }

      const delBtn = document.createElement('button');
      delBtn.type = 'button';
      delBtn.className = 'btn btn-outline-danger btn-sm';
      delBtn.textContent = '×';
      delBtn.title = 'Удалить переменную';
      delBtn.dataset.removeVar = v.name;
      delBtn.addEventListener('click', () => deleteVar(v.name));
      control.appendChild(delBtn);

      const badge = document.createElement('span');
      badge.className = 'badge text-bg-warning unsaved-badge d-none';
      badge.textContent = 'не сохранено';
      control.appendChild(badge);

      cardBody.appendChild(control);
      field.appendChild(cardBody);
      col.appendChild(field);
      form.appendChild(col);
    }
  }

  function createDragHandle(idx, col) {
    const handle = document.createElement('button');
    handle.type = 'button';
    handle.className = 'btn btn-link btn-sm p-0 vars-drag-handle';
    handle.title = 'Перетащить';
    handle.textContent = '⋮⋮';
    handle.draggable = true;
    handle.addEventListener('dragstart', (ev) => {
      state.dragVarIndex = idx;
      ev.dataTransfer.effectAllowed = 'move';
      ev.dataTransfer.setData('text/plain', String(idx));
      col.classList.add('dragging');
    });
    handle.addEventListener('dragend', () => {
      state.dragVarIndex = null;
      clearDragClasses();
    });
    return handle;
  }

  function clearDragClasses() {
    document.querySelectorAll('#vars-form .vars-item').forEach((item) => {
      item.classList.remove('dragging');
      item.classList.remove('drag-over');
    });
  }

  async function reorderVars(from, to) {
    if (!state.current || !Array.isArray(state.current.vars)) return;
    const scenarioName = state.currentName;
    const token = state.viewToken;
    const formValues = collectVars();
    const vars = [...state.current.vars];
    const moved = vars.splice(from, 1)[0];
    vars.splice(to, 0, moved);
    state.current.vars = vars;
    renderVarsForm();
    for (const [name, value] of Object.entries(formValues)) setFieldValue(name, value);
    const order = vars.map((v) => (v.separator ? '#' + v.line : v.name));
    try {
      const resp = await api('POST', '/api/scenarios/' + encodeURIComponent(scenarioName) + '/vars', {
        vars: {},
        order,
        version: state.current ? state.current.version : undefined,
      });
      if (scenarioName !== state.currentName || token !== state.viewToken) return;
      if (state.current && resp.version) state.current.version = resp.version;
      await loadScenarioDetail();
      if (scenarioName !== state.currentName || token !== state.viewToken || !state.current) return;
      for (const [name, value] of Object.entries(formValues)) setFieldValue(name, value);
    } catch (err) {
      if (scenarioName !== state.currentName || token !== state.viewToken) return;
      toast(err.message);
      await loadScenarioDetail();
      if (scenarioName !== state.currentName || token !== state.viewToken || !state.current) return;
      for (const [name, value] of Object.entries(formValues)) setFieldValue(name, value);
    }
  }

  function setFieldValue(name, value) {
    const field = document.querySelector('.field[data-var="' + cssEscape(name) + '"]');
    if (!field) return;
    const input = field.querySelector('input, select');
    if (!input) return;
    if (input.type === 'checkbox') {
      input.checked = value === 'true' || value === '1';
    } else {
      input.value = value;
    }
  }

  function markFieldUnsaved(name, unsaved) {
    const field = document.querySelector('.field[data-var="' + cssEscape(name) + '"]');
    if (!field) return;
    field.classList.toggle('unsaved', unsaved);
    const badge = field.querySelector('.unsaved-badge');
    if (badge) badge.classList.toggle('d-none', !unsaved);
  }

  function cssEscape(value) {
    if (window.CSS && CSS.escape) return CSS.escape(value);
    return String(value).replace(/[\\"\n\r]/g, '\\$&');
  }

  async function regenerateVar(name) {
    const scenarioName = state.currentName;
    const token = state.viewToken;
    if (!scenarioName) return;
    try {
      const detail = await api('GET', '/api/scenarios/' + encodeURIComponent(scenarioName));
      if (scenarioName !== state.currentName || token !== state.viewToken) return;
      const v = (detail.vars || []).find((item) => item.name === name);
      if (v) setFieldValue(name, v.value);
    } catch (err) {
      if (scenarioName === state.currentName && token === state.viewToken) toast(err.message);
    }
  }

  async function deleteVar(name) {
    if (!state.currentName) return;
    const usedIn = findVarUsage(name);
    let message = 'Удалить переменную ' + name + ' из сценария?';
    if (usedIn.length) {
      message = 'Переменная ' + name + ' всё ещё используется в шагах: ' + usedIn.join(', ') +
        '. После удаления сценарий будет с ошибками валидации, пока ссылки не будут исправлены. Удалить переменную?';
    }
    const confirmed = await askConfirm('Удаление переменной', message);
    if (!confirmed || !state.currentName) return;
    const scenarioName = state.currentName;
    const token = state.viewToken;
    const formValues = collectVars();
    try {
      const resp = await api('POST', '/api/scenarios/' + encodeURIComponent(scenarioName) + '/vars', {
        vars: {},
        remove: [name],
        version: state.current ? state.current.version : undefined,
      });
      if (scenarioName !== state.currentName || token !== state.viewToken) return;
      const errors = resp.errors || [];
      if (state.current && resp.version) state.current.version = resp.version;
      toast(errors.length
        ? 'Переменная удалена, но сценарий теперь с ошибками валидации: ' + errors.join('; ')
        : 'Переменная удалена: ' + name, errors.length === 0);
      await loadScenarioDetail();
      if (scenarioName !== state.currentName || token !== state.viewToken || !state.current) return;
      for (const [varName, value] of Object.entries(formValues)) {
        if (varName !== name) setFieldValue(varName, value);
      }
    } catch (err) {
      if (scenarioName === state.currentName && token === state.viewToken) toast(err.message);
    }
  }

  async function addSeparator() {
    if (!state.currentName) return;
    const scenarioName = state.currentName;
    const token = state.viewToken;
    const formValues = collectVars();
    try {
      const resp = await api('POST', '/api/scenarios/' + encodeURIComponent(scenarioName) + '/vars', {
        vars: {},
        add_separator: true,
        version: state.current ? state.current.version : undefined,
      });
      if (scenarioName !== state.currentName || token !== state.viewToken) return;
      if (state.current && resp.version) state.current.version = resp.version;
      await loadScenarioDetail();
      if (scenarioName !== state.currentName || token !== state.viewToken || !state.current) return;
      for (const [varName, value] of Object.entries(formValues)) setFieldValue(varName, value);
    } catch (err) {
      if (scenarioName === state.currentName && token === state.viewToken) toast(err.message);
    }
  }

  async function deleteSeparator(line) {
    if (!state.currentName) return;
    const confirmed = await askConfirm('Удалить разделитель', 'Убрать разделитель переменных?');
    if (!confirmed || !state.currentName) return;
    const scenarioName = state.currentName;
    const token = state.viewToken;
    const formValues = collectVars();
    try {
      const resp = await api('POST', '/api/scenarios/' + encodeURIComponent(scenarioName) + '/vars', {
        vars: {},
        remove_separator: line,
        version: state.current ? state.current.version : undefined,
      });
      if (scenarioName !== state.currentName || token !== state.viewToken) return;
      if (state.current && resp.version) state.current.version = resp.version;
      await loadScenarioDetail();
      if (scenarioName !== state.currentName || token !== state.viewToken || !state.current) return;
      for (const [varName, value] of Object.entries(formValues)) setFieldValue(varName, value);
    } catch (err) {
      if (scenarioName === state.currentName && token === state.viewToken) toast(err.message);
    }
  }

  function collectVars() {
    const vars = {};
    document.querySelectorAll('#vars-form input[data-var], #vars-form select[data-var]').forEach((input) => {
      if (input.type === 'checkbox') {
        vars[input.dataset.var] = input.checked ? 'true' : 'false';
      } else {
        vars[input.dataset.var] = input.value;
      }
    });
    return vars;
  }

  function newRunState() {
    return {
      steps: new Map(), order: [], changed: new Map(), persisted: new Set(), skipped: new Set(),
      initial: {}, topNames: new Set(), active: true, finished: false, paused: false, stepByStep: false,
    };
  }

  function ensureStep(run, name, line) {
    let step = run.steps.get(name);
    if (!step) {
      step = { name, line, status: 'running', error: '', items: [] };
      run.steps.set(name, step);
      run.order.push(name);
    }
    if (line && !step.line) step.line = line;
    return step;
  }

  function applyEvent(stepState, ev, live) {
    if (ev.type === 'step_started') {
      stepState.paused = false;
      ensureStep(stepState, ev.step, ev.line);
      return;
    }
    if (stepState.order.length === 0 && ev.step) {
      ensureStep(stepState, ev.step, ev.line);
    }
    const targetName = GLOBAL_EVENT_TYPES.has(ev.type)
      ? '$run'
      : (ev.step || (stepState.order.length ? stepState.order[stepState.order.length - 1] : '$run'));
    const step = ensureStep(stepState, targetName, ev.line);

    switch (ev.type) {
      case 'request':
        step.items.push({
          type: 'request', line: ev.line, command: ev.command,
          method: ev.method, url: ev.url, headers: ev.headers, body: ev.body,
        });
        break;
      case 'response':
        step.items.push({ type: 'response', ev });
        break;
      case 'var_set':
        step.items.push({ type: 'var_set', name: ev.name, value: ev.value, line: ev.line, top: ev.top });
        if (live && ev.top && state.current) {
          if (stepState.topNames.has(ev.name)) {
            setFieldValue(ev.name, ev.value);
            stepState.changed.set(ev.name, ev.value);
            stepState.persisted.delete(ev.name);
            markFieldUnsaved(ev.name, true);
          }
        }
        break;
      case 'assert':
        step.items.push({ type: 'assert', name: ev.name, passed: ev.passed, line: ev.line });
        break;
      case 'persisted':
        for (const name of ev.vars || []) {
          stepState.changed.delete(name);
          stepState.persisted.add(name);
          if (live) markFieldUnsaved(name, false);
        }
        step.items.push({ type: 'note', kind: 'ok', text: 'Сохранено в файл: ' + (ev.vars || []).join(', ') });
        break;
      case 'vars_save_skipped':
        for (const name of ev.vars || []) {
          stepState.skipped.add(name);
          if (live) markFieldUnsaved(name, true);
        }
        step.items.push({
          type: 'note', kind: 'warn',
          text: 'Не сохранено (файл изменён вручную): ' + (ev.vars || []).join(', '),
        });
        break;
      case 'step_paused':
        stepState.paused = true;
        step.items.push({ type: 'note', kind: 'info', text: 'Пауза — ожидание следующего шага' });
        break;
      case 'step_done':
        step.status = ev.status;
        step.error = ev.error || '';
        break;
      case 'run_done':
        stepState.paused = false;
        step.runStatus = ev.status;
        if (ev.status === 'success') step.status = 'done';
        else if (ev.status === 'canceled') step.status = 'stopped';
        else step.status = 'failed';
        step.items.push({
          type: 'note',
          kind: ev.status === 'success' ? 'ok' : ev.status === 'canceled' ? 'warn' : 'err',
          text: 'Прогон завершён: ' + ev.status + (ev.error ? ' — ' + ev.error : ''),
        });
        break;
      default:
        break;
    }
  }

  function badgeClass(status) {
    switch (status) {
      case 'done':
      case 'success':
        return 'text-bg-success';
      case 'stopped':
      case 'canceled':
        return 'text-bg-warning';
      case 'failed':
        return 'text-bg-danger';
      default:
        return 'text-bg-primary';
    }
  }

  function textValue(value) {
    if (Array.isArray(value)) return value.join('\n');
    if (typeof value === 'string') return value;
    if (value === undefined || value === null) return '';
    return JSON.stringify(value, null, 2);
  }

  function payloadText(value) {
    if (typeof value === 'string') return value;
    if (value === undefined || value === null) return '';
    return JSON.stringify(value, null, 2);
  }

  function addCopyButton(block, text, label) {
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'btn btn-outline-secondary btn-sm py-0 px-2 mt-2';
    btn.textContent = label;
    btn.addEventListener('click', async () => {
      try {
        await copyToClipboard(text);
        toast('Скопировано', true);
      } catch (err) {
        toast(err.message);
      }
    });
    block.appendChild(btn);
  }

  async function copyToClipboard(text) {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
      return;
    }
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.style.position = 'fixed';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    ta.select();
    try {
      if (!document.execCommand('copy')) throw new Error('Не удалось скопировать');
    } finally {
      ta.remove();
    }
  }

  function renderTimeline(container, stepState, onlyStep) {
    if (!stepState || stepState.order.length === 0) return;
    let names = onlyStep ? [onlyStep] : stepState.order;
    if (!onlyStep && names.includes('$run')) {
      names = names.filter((name) => name !== '$run').concat('$run');
    }
    for (const name of names) {
      if (!stepState.steps.has(name)) continue;
      const step = stepState.steps.get(name);
      const isRun = name === '$run';
      const title = isRun ? (step.runStatus ? 'Итог прогона' : 'Прогон') : step.name;
      const displayStatus = isRun && step.runStatus ? step.runStatus : step.status;
      const card = document.createElement('div');
      card.className = 'card step-card status-' + step.status + (isRun ? ' run-card' : '');
      card.dataset.step = name;
      card.dataset.status = displayStatus;

      const head = document.createElement('div');
      head.className = 'card-header step-header py-2 d-flex justify-content-between align-items-center fw-semibold';
      head.innerHTML = '<span>' + esc(title) + (step.line ? ' <span class="step-line">(стр.' + esc(step.line) + ')</span>' : '') + '</span>' +
        '<span class="badge ' + badgeClass(displayStatus) + '">' + esc(displayStatus) + '</span>';
      card.appendChild(head);

      const body = document.createElement('div');
      body.className = 'card-body step-body p-3 d-flex flex-column gap-2';

      for (const item of step.items) {
        const block = document.createElement('div');
        block.className = 'event-block';
        if (item.type === 'request') {
          const title = 'Запрос' +
            (item.method && item.url ? ' — ' + esc(item.method) + ' ' + esc(item.url) : '') +
            (item.line ? ' (стр. ' + esc(item.line) + ')' : '');
          let html = '<div class="event-title">' + title + '</div>' +
            '<pre>' + esc(item.command) + '</pre>';
          if (item.headers && item.headers.length) {
            html += '<details class="mt-2"><summary class="event-title">Заголовки запроса</summary><pre>' +
              esc(textValue(item.headers)) + '</pre></details>';
          }
          if (item.body !== undefined && item.body !== null && item.body !== '') {
            html += '<div class="event-title mt-2">Тело запроса</div><pre>' + esc(payloadText(item.body)) + '</pre>';
          }
          block.innerHTML = html;
          addCopyButton(block, item.command, 'Копировать curl');
        } else if (item.type === 'response') {
          const ev = item.ev;
          let html = '';
          if (ev.kind === 'curl') {
            html += '<div class="event-title">Ответ curl — статус ' + esc(ev.status) +
              (ev.exit !== undefined ? ', exit ' + esc(ev.exit) : '') + '</div>';
            if (textValue(ev.stderr)) {
              html += '<div class="event-title mt-2">stderr</div><pre class="event-stderr">' +
                esc(textValue(ev.stderr)) + '</pre>';
            }
            if (textValue(ev.headers)) {
              html += '<details class="mt-2"><summary class="event-title">Заголовки ответа</summary><pre>' +
                esc(textValue(ev.headers)) + '</pre></details>';
            }
            html += '<div class="event-title mt-2">Тело ответа</div><pre>' + esc(payloadText(ev.body)) + '</pre>';
            block.innerHTML = html;
            if (ev.body !== undefined && ev.body !== null && ev.body !== '') {
              addCopyButton(block, payloadText(ev.body), 'Копировать тело');
            }
          } else {
            html += '<div class="event-title">Команда — exit ' + esc(ev.exit) + '</div>';
            if (textValue(ev.stderr)) {
              html += '<div class="event-title mt-2">stderr</div><pre class="event-stderr">' +
                esc(textValue(ev.stderr)) + '</pre>';
            }
            html += '<div class="event-title mt-2">stdout</div><pre>' + esc(payloadText(ev.out)) + '</pre>';
            block.innerHTML = html;
            if (ev.out !== undefined && ev.out !== null && ev.out !== '') {
              addCopyButton(block, payloadText(ev.out), 'Копировать stdout');
            }
          }
        } else if (item.type === 'var_set') {
          block.innerHTML = '<div class="event-title">Присваивание' + (item.top ? ' (сохраняется)' : ' (локально)') + '</div>' +
            '<pre>' + esc(item.name) + ' = ' + esc(item.value) + '</pre>';
        } else if (item.type === 'assert') {
          block.classList.add(item.passed ? 'msg-ok' : 'msg-err');
          block.innerHTML = '<div class="event-title">' + (item.passed ? '✓ ' : '✗ ') + esc(item.name || '') + '</div>';
        } else if (item.type === 'note') {
          block.classList.add('msg-' + (item.kind || 'err'));
          block.innerHTML = '<pre>' + esc(item.text) + '</pre>';
        }
        body.appendChild(block);
      }

      if (step.error) {
        const errBlock = document.createElement('div');
        errBlock.className = 'event-block msg-err';
        errBlock.innerHTML = '<div class="event-title">Ошибка шага</div><pre>' + esc(step.error) + '</pre>';
        body.appendChild(errBlock);
      }

      card.appendChild(body);
      const existing = container.querySelector('.step-card[data-step="' + cssEscape(name) + '"]');
      if (existing) {
        existing.replaceWith(card);
      } else {
        container.appendChild(card);
      }
    }
    const runCard = container.querySelector('.step-card[data-step="$run"]');
    if (runCard) container.appendChild(runCard);
  }

  function clearRunUI() {
    byId('timeline').innerHTML = '';
    byId('run-status').textContent = '';
    byId('run-status').className = 'run-status small text-secondary';
    byId('btn-cancel').classList.add('d-none');
    byId('btn-next').classList.add('d-none');
    byId('btn-next').disabled = false;
    byId('btn-run').disabled = false;
    byId('btn-run-step').disabled = false;
    document.querySelectorAll('.field').forEach((f) => {
      f.classList.remove('unsaved');
      const b = f.querySelector('.unsaved-badge');
      if (b) b.classList.add('d-none');
    });
  }

  function closeEventSource() {
    if (state.eventSource) {
      state.eventSource.close();
      state.eventSource = null;
    }
  }

  async function refreshScenarioVersion() {
    const name = state.currentName;
    if (!name) return;
    try {
      const detail = await api('GET', '/api/scenarios/' + encodeURIComponent(name));
      if (name === state.currentName && state.current && detail) {
        state.current.version = detail.version;
      }
    } catch (_) { }
  }

  async function saveVars() {
    if (!state.currentName) return;
    const scenarioName = state.currentName;
    const token = state.viewToken;
    const values = collectVars();
    const button = byId('btn-save-vars');
    button.disabled = true;
    try {
      const resp = await api('POST', '/api/scenarios/' + encodeURIComponent(scenarioName) + '/vars', {
        vars: values,
        version: state.current ? state.current.version : undefined,
      });
      if (scenarioName !== state.currentName || token !== state.viewToken) return;
      if (state.current && resp.version) state.current.version = resp.version;
      const saved = resp.saved || [];
      for (const name of saved) {
        markFieldUnsaved(name, false);
        const v = (state.current && state.current.vars ? state.current.vars : []).find((item) => item.name === name);
        if (v) {
          v.value = values[name];
          v.expression = values[name];
        }
        if (state.run) {
          state.run.changed.delete(name);
          state.run.skipped.delete(name);
        }
      }
      toast(saved.length ? 'Сохранено в файл: ' + saved.join(', ') : 'Изменений нет', true);
    } catch (err) {
      toast(err.message);
    } finally {
      button.disabled = false;
    }
  }

  async function startRun(stepByStep = false) {
    if (!state.currentName) return;
    closeEventSource();
    clearRunUI();
    const run = newRunState();
    run.stepByStep = stepByStep;
    run.initial = collectVars();
    run.topNames = new Set((state.current ? state.current.vars || [] : [])
      .filter((v) => v.name && !v.separator)
      .map((v) => v.name));
    const runToken = state.viewToken;
    state.run = run;
    byId('btn-run').disabled = true;
    byId('btn-run-step').disabled = true;
    byId('run-status').textContent = 'Запуск...';
    byId('run-status').className = 'run-status small text-secondary';

    const payload = { scenario: state.currentName, vars: collectVars() };
    const startStep = byId('run-start-step').value;
    if (startStep) payload.start_step = startStep;
    if (stepByStep) payload.step_by_step = true;

    let runId;
    try {
      const resp = await api('POST', '/api/runs', payload);
      runId = resp.run_id;
    } catch (err) {
      byId('btn-run').disabled = false;
      byId('btn-run-step').disabled = false;
      byId('run-status').textContent = 'Ошибка запуска';
      byId('run-status').className = 'run-status small text-danger';
      toast(err.message);
      return;
    }

    if (runToken !== state.viewToken || !state.currentName) {
      try {
        await api('POST', '/api/runs/' + encodeURIComponent(runId) + '/cancel', undefined);
      } catch (_) { }
      byId('btn-run').disabled = false;
      byId('btn-run-step').disabled = false;
      byId('run-status').textContent = '';
      return;
    }

    run.runId = runId;
    byId('btn-cancel').classList.remove('d-none');
    byId('btn-cancel').disabled = false;
    byId('run-status').textContent = 'Выполняется...';

    const source = new EventSource('/api/runs/' + encodeURIComponent(runId) + '/events');
    state.eventSource = source;
    let reconnectErrors = 0;

    source.onopen = () => { reconnectErrors = 0; };

    for (const type of EVENT_TYPES) {
      source.addEventListener(type, (msg) => {
        let ev;
        try { ev = JSON.parse(msg.data); } catch (_) { return; }
        ev.type = type;
        applyEvent(run, ev, true);
        const changedStep = GLOBAL_EVENT_TYPES.has(type)
          ? '$run'
          : (ev.step || (run.order.length ? run.order[run.order.length - 1] : '$run'));
        renderTimeline(byId('timeline'), run, changedStep);
        if (type === 'step_paused') {
          run.paused = true;
          byId('btn-next').classList.remove('d-none');
          byId('btn-next').disabled = false;
          byId('run-status').textContent = 'Пауза после шага ' + ev.step;
          byId('run-status').className = 'run-status small text-warning';
        }
        if (type === 'step_started') {
          run.paused = false;
          byId('btn-next').classList.add('d-none');
          if (run.active) {
            byId('run-status').textContent = 'Выполняется...';
            byId('run-status').className = 'run-status small text-secondary';
          }
        }
        if (type === 'persisted') refreshScenarioVersion();
        if (type === 'run_done') {
          refreshScenarioVersion();
          run.finished = true;
          run.active = false;
          closeEventSource();
          byId('btn-run').disabled = false;
          byId('btn-run-step').disabled = false;
          byId('btn-cancel').classList.add('d-none');
          byId('btn-next').classList.add('d-none');
          if (ev.status === 'success') {
            byId('run-status').textContent = 'Готово: success';
            byId('run-status').className = 'run-status small text-success';
            for (const name of [...run.changed.keys()]) {
              if (!run.skipped.has(name)) {
                markFieldUnsaved(name, false);
                run.changed.delete(name);
              }
            }
          } else if (ev.status === 'canceled') {
            byId('run-status').textContent = 'Отменено';
            byId('run-status').className = 'run-status small text-secondary';
            for (const name of run.changed.keys()) markFieldUnsaved(name, true);
          } else {
            byId('run-status').textContent = 'Ошибка: ' + (ev.error || ev.status);
            byId('run-status').className = 'run-status small text-danger';
            for (const name of run.changed.keys()) markFieldUnsaved(name, true);
          }
        }
      });
    }

    source.onerror = () => {
      if (run.finished) return;
      reconnectErrors += 1;
      if (source.readyState === EventSource.CLOSED || reconnectErrors >= 3) {
        run.finished = true;
        run.active = false;
        closeEventSource();
        byId('btn-run').disabled = false;
        byId('btn-run-step').disabled = false;
        byId('btn-cancel').classList.add('d-none');
        byId('btn-next').classList.add('d-none');
        if (byId('run-status').textContent === 'Выполняется...') {
          byId('run-status').textContent = 'Соединение потеряно';
          byId('run-status').className = 'run-status small text-danger';
        }
      }
    };
  }

  async function nextStep() {
    const run = state.run;
    if (!run || !run.runId || !run.active || !run.paused) return;
    const button = byId('btn-next');
    button.disabled = true;
    try {
      await api('POST', '/api/runs/' + encodeURIComponent(run.runId) + '/next', undefined);
      if (state.run !== run) return;
      run.paused = false;
      button.classList.add('d-none');
      byId('run-status').textContent = 'Выполняется...';
      byId('run-status').className = 'run-status small text-secondary';
    } catch (err) {
      toast(err.message);
      if (state.run === run) button.disabled = false;
    }
  }

  async function cancelRun() {
    if (!state.run || !state.run.runId || !state.run.active) return;
    byId('btn-cancel').disabled = true;
    try {
      await api('POST', '/api/runs/' + encodeURIComponent(state.run.runId) + '/cancel', undefined);
      if (state.run && !state.run.finished) byId('run-status').textContent = 'Отмена...';
    } catch (err) {
      toast(err.message);
      byId('btn-cancel').disabled = false;
    }
  }

  function switchTab(tab) {
    state.activeTab = tab;
    byId('tab-run').classList.toggle('active', tab === 'run');
    byId('tab-logs').classList.toggle('active', tab === 'logs');
    byId('tab-editor').classList.toggle('active', tab === 'editor');
    byId('tab-content-run').classList.toggle('d-none', tab !== 'run');
    byId('tab-content-logs').classList.toggle('d-none', tab !== 'logs');
    byId('tab-content-editor').classList.toggle('d-none', tab !== 'editor');
    if (tab === 'logs') loadLogs();
    if (tab === 'editor') {
      if (!state.editor) {
        state.editor = buildEditorState();
        renderEditorSteps();
      }
    }
  }

  function buildEditorState() {
    const steps = state.current && state.current.steps ? state.current.steps : [];
    return {
      steps: steps.map((step) => ({
        name: step.name,
        script: step.script || '',
        vars: (step.vars || []).map((v) => ({
          name: v.name,
          value: v.expression !== undefined ? v.expression : v.value,
          comment: v.comment || '',
          options: v.options || null,
          generator: !!v.generator,
          type: v.type || '',
        })),
      })),
    };
  }

  function highlightScript(text) {
    let out = '';
    let last = 0;
    HIGHLIGHT_RE.lastIndex = 0;
    let match = HIGHLIGHT_RE.exec(text);
    while (match) {
      out += esc(text.slice(last, match.index));
      let cls = 'tok-var';
      if (match[1]) cls = 'tok-string';
      else if (match[2]) cls = 'tok-comment';
      else if (match[3]) cls = 'tok-kw';
      else if (match[4]) cls = 'tok-assign';
      else if (match[5]) cls = 'tok-fn';
      else if (match[6]) cls = 'tok-cmd';
      out += '<span class="' + cls + '">' + esc(match[0]) + '</span>';
      last = match.index + match[0].length;
      match = HIGHLIGHT_RE.exec(text);
    }
    out += esc(text.slice(last));
    return out;
  }

  function highlightYAML(text) {
    let out = '';
    let last = 0;
    YAML_HIGHLIGHT_RE.lastIndex = 0;
    let match = YAML_HIGHLIGHT_RE.exec(text);
    while (match) {
      out += esc(text.slice(last, match.index));
      let cls = 'tok-kw';
      if (match[1]) cls = 'tok-string';
      else if (match[2]) cls = 'tok-comment';
      else if (match[3]) cls = 'tok-var';
      else if (match[4]) cls = 'tok-key';
      else if (match[5]) cls = 'tok-kw';
      out += '<span class="' + cls + '">' + esc(match[0]) + '</span>';
      last = match.index + match[0].length;
      match = YAML_HIGHLIGHT_RE.exec(text);
    }
    out += esc(text.slice(last));
    return out;
  }

  function bindCodeHighlight(ta, code, highlighter) {
    const pre = code.parentElement;
    const sync = () => {
      code.innerHTML = highlighter(ta.value) + '\n';
      pre.scrollTop = ta.scrollTop;
      pre.scrollLeft = ta.scrollLeft;
    };
    ta.addEventListener('input', sync);
    ta.addEventListener('scroll', () => {
      pre.scrollTop = ta.scrollTop;
      pre.scrollLeft = ta.scrollLeft;
    });
    sync();
    return sync;
  }

  function createScriptEditor(step) {
    const wrap = document.createElement('div');
    wrap.className = 'code-editor';
    const pre = document.createElement('pre');
    pre.className = 'code-highlight';
    pre.setAttribute('aria-hidden', 'true');
    const code = document.createElement('code');
    pre.appendChild(code);
    const ta = document.createElement('textarea');
    ta.className = 'code-input-editor form-control';
    ta.rows = 10;
    ta.spellcheck = false;
    ta.setAttribute('wrap', 'off');
    ta.value = step.script;
    ta.addEventListener('input', () => { step.script = ta.value; });
    wrap.appendChild(pre);
    wrap.appendChild(ta);
    bindCodeHighlight(ta, code, highlightScript);
    return wrap;
  }

  function addEditorStep() {
    if (!state.editor) {
      state.editor = buildEditorState();
    }
    const names = new Set(state.editor.steps.map((step) => step.name));
    let index = 1;
    let name = 'step_' + index;
    while (names.has(name)) {
      index += 1;
      name = 'step_' + index;
    }
    state.editor.steps.push({ name, script: 'echo "hello"\n', vars: [] });
    renderEditorSteps();
    const inputs = document.querySelectorAll('#editor-steps .editor-step-name');
    if (inputs.length) {
      const last = inputs[inputs.length - 1];
      last.focus();
      last.select();
    }
  }

  function renderEditorSteps() {
    const container = byId('editor-steps');
    container.innerHTML = '';
    if (!state.editor) return;
    for (let idx = 0; idx < state.editor.steps.length; idx += 1) {
      const step = state.editor.steps[idx];
      const card = document.createElement('div');
      card.className = 'card mb-3 editor-step-card';
      card.dataset.step = step.name;
      card.addEventListener('dragover', (ev) => {
        if (state.editorDragIndex === null || state.editorDragIndex === idx) return;
        ev.preventDefault();
        ev.dataTransfer.dropEffect = 'move';
        clearEditorDragClasses();
        card.classList.add('drag-over');
      });
      card.addEventListener('dragleave', () => card.classList.remove('drag-over'));
      card.addEventListener('drop', (ev) => {
        ev.preventDefault();
        const from = state.editorDragIndex;
        state.editorDragIndex = null;
        clearEditorDragClasses();
        if (from === null || from === idx) return;
        reorderEditorSteps(from, idx);
      });

      const header = document.createElement('div');
      header.className = 'card-header bg-body d-flex align-items-center gap-2';
      const handle = document.createElement('button');
      handle.type = 'button';
      handle.className = 'btn btn-link btn-sm p-0 vars-drag-handle editor-step-handle';
      handle.title = 'Перетащить шаг';
      handle.textContent = '⋮⋮';
      handle.draggable = true;
      handle.addEventListener('dragstart', (ev) => {
        state.editorDragIndex = idx;
        ev.dataTransfer.effectAllowed = 'move';
        ev.dataTransfer.setData('text/plain', String(idx));
        card.classList.add('dragging');
      });
      handle.addEventListener('dragend', () => {
        state.editorDragIndex = null;
        clearEditorDragClasses();
      });
      header.appendChild(handle);
      const nameInput = document.createElement('input');
      nameInput.className = 'form-control form-control-sm font-monospace editor-step-name';
      nameInput.type = 'text';
      nameInput.placeholder = 'имя_шага';
      nameInput.value = step.name;
      nameInput.addEventListener('input', () => { step.name = nameInput.value; });
      header.appendChild(nameInput);
      const delStepBtn = document.createElement('button');
      delStepBtn.type = 'button';
      delStepBtn.className = 'btn btn-outline-danger btn-sm ms-auto';
      delStepBtn.textContent = 'Удалить шаг';
      delStepBtn.addEventListener('click', async () => {
        const confirmed = await askConfirm('Удаление шага', 'Удалить шаг ' + step.name + '?');
        if (!confirmed) return;
        state.editor.steps.splice(state.editor.steps.indexOf(step), 1);
        renderEditorSteps();
      });
      header.appendChild(delStepBtn);
      card.appendChild(header);

      const body = document.createElement('div');
      body.className = 'card-body p-3';

      const varsHead = document.createElement('div');
      varsHead.className = 'd-flex align-items-center gap-2 mb-2';
      varsHead.innerHTML = '<span class="small fw-semibold">Локальные переменные</span>';
      const addVarBtn = document.createElement('button');
      addVarBtn.type = 'button';
      addVarBtn.className = 'btn btn-outline-secondary btn-sm py-0 px-2';
      addVarBtn.textContent = '+ Добавить';
      addVarBtn.addEventListener('click', () => {
        step.vars.push({ name: '', value: '', comment: '', generator: false, type: '' });
        renderEditorSteps();
        const inputs = container.querySelectorAll('.editor-vars input[data-field="name"]');
        if (inputs.length) inputs[inputs.length - 1].focus();
      });
      varsHead.appendChild(addVarBtn);
      body.appendChild(varsHead);

      if (step.vars.length === 0) {
        const empty = document.createElement('div');
        empty.className = 'small text-secondary mb-2';
        empty.textContent = 'Локальных переменных нет';
        body.appendChild(empty);
      } else {
        const table = document.createElement('table');
        table.className = 'table table-sm editor-vars mb-2';
        const tbody = document.createElement('tbody');
        for (const v of step.vars) {
          const tr = document.createElement('tr');

          const nameInput = document.createElement('input');
          nameInput.className = 'form-control form-control-sm font-monospace';
          nameInput.type = 'text';
          nameInput.placeholder = 'NAME';
          nameInput.value = v.name;
          nameInput.dataset.field = 'name';
          nameInput.addEventListener('input', () => { v.name = nameInput.value; });

          const valueInput = document.createElement('input');
          valueInput.className = 'form-control form-control-sm font-monospace';
          valueInput.type = 'text';
          valueInput.placeholder = 'значение или RAND_UUID()';
          valueInput.value = v.value;
          valueInput.dataset.field = 'value';
          valueInput.addEventListener('input', () => { v.value = valueInput.value; });

          const commentInput = document.createElement('input');
          commentInput.className = 'form-control form-control-sm';
          commentInput.type = 'text';
          commentInput.placeholder = 'комментарий';
          commentInput.value = v.comment;
          commentInput.dataset.field = 'comment';
          commentInput.addEventListener('input', () => { v.comment = commentInput.value; });

          for (const [input, cls] of [[nameInput, 'var-name'], [valueInput, 'var-value'], [commentInput, 'var-comment']]) {
            const td = document.createElement('td');
            td.className = cls;
            td.appendChild(input);
            tr.appendChild(td);
          }

          const tdDel = document.createElement('td');
          tdDel.className = 'text-end var-del';
          const delBtn = document.createElement('button');
          delBtn.type = 'button';
          delBtn.className = 'btn btn-outline-danger btn-sm py-0 px-2';
          delBtn.title = 'Удалить переменную';
          delBtn.textContent = '×';
          delBtn.addEventListener('click', async () => {
            const used = scriptUsesVar(step.script, v.name);
            const message = used
              ? 'Переменная ' + v.name + ' всё ещё используется в скрипте шага ' + step.name + '. Удалить её?'
              : 'Удалить локальную переменную ' + (v.name || '(без имени)') + ' из шага ' + step.name + '?';
            const confirmed = await askConfirm('Удаление переменной', message);
            if (!confirmed) return;
            step.vars.splice(step.vars.indexOf(v), 1);
            renderEditorSteps();
          });
          tdDel.appendChild(delBtn);
          tr.appendChild(tdDel);
          tbody.appendChild(tr);
        }
        table.appendChild(tbody);
        const tableWrap = document.createElement('div');
        tableWrap.className = 'table-responsive';
        tableWrap.appendChild(table);
        body.appendChild(tableWrap);
      }

      const scriptLabel = document.createElement('label');
      scriptLabel.className = 'form-label small fw-semibold mb-1';
      scriptLabel.textContent = 'Скрипт шага';
      body.appendChild(scriptLabel);
      body.appendChild(createScriptEditor(step));

      card.appendChild(body);
      container.appendChild(card);
    }
  }

  function clearEditorDragClasses() {
    document.querySelectorAll('#editor-steps .editor-step-card').forEach((card) => {
      card.classList.remove('dragging');
      card.classList.remove('drag-over');
    });
  }

  function reorderEditorSteps(from, to) {
    if (!state.editor) return;
    const steps = state.editor.steps;
    const moved = steps.splice(from, 1)[0];
    steps.splice(to, 0, moved);
    renderEditorSteps();
  }

  async function saveEditor() {
    if (!state.currentName || !state.editor) return;
    const scenarioName = state.currentName;
    const token = state.viewToken;
    const button = byId('btn-save-editor');
    button.disabled = true;
    const steps = state.editor.steps.map((step) => ({
      name: step.name.trim(),
      script: step.script,
      vars: step.vars
        .filter((v) => v.name.trim() || v.value.trim() || v.comment.trim())
        .map((v) => {
          const item = {
            name: v.name,
            value: v.value,
            comment: v.comment,
            generator: !!v.generator,
            type: v.type || '',
          };
          if (v.options && v.options.length) item.options = v.options;
          return item;
        }),
    }));
    try {
      const resp = await api('POST', '/api/scenarios/' + encodeURIComponent(scenarioName) + '/edit', {
        steps,
        version: state.current ? state.current.version : undefined,
      });
      if (scenarioName !== state.currentName || token !== state.viewToken) return;
      if (state.current && resp.version) state.current.version = resp.version;
      toast('Сценарий сохранён', true);
      state.editor.steps.forEach((step, index) => { step.name = steps[index].name; });
      renderEditorSteps();
      if (state.current) {
        state.current.steps = steps.map((step) => ({
          name: step.name,
          script: step.script,
          vars: step.vars.map((v) => ({
            name: v.name,
            value: v.value,
            expression: v.value,
            comment: v.comment,
            options: v.options || null,
            generator: v.generator,
            type: v.type,
          })),
        }));
        state.current.errors = [];
        renderScenarioHeader();
        renderStartStepOptions();
      }
    } catch (err) {
      if (scenarioName === state.currentName && token === state.viewToken) toast(err.message);
    } finally {
      button.disabled = false;
    }
  }

  async function reloadEditor() {
    if (!state.currentName) return;
    const scenarioName = state.currentName;
    const token = state.viewToken;
    const formValues = collectVars();
    await loadScenarioDetail();
    if (scenarioName !== state.currentName || token !== state.viewToken || !state.current) return;
    for (const [varName, value] of Object.entries(formValues)) setFieldValue(varName, value);
    state.editor = buildEditorState();
    renderEditorSteps();
  }

  function showAddVarPanel(show) {
    const panel = byId('add-var-panel');
    panel.classList.toggle('d-none', !show);
    if (show) byId('add-var-name').focus();
  }

  async function submitAddVar(event) {
    event.preventDefault();
    if (!state.currentName) return;
    const scenarioName = state.currentName;
    const token = state.viewToken;
    const name = byId('add-var-name').value.trim();
    const value = byId('add-var-value').value;
    const comment = byId('add-var-comment').value.trim();
    if (!name) {
      toast('Укажите имя переменной');
      return;
    }
    const button = byId('btn-add-var-submit');
    const formValues = collectVars();
    button.disabled = true;
    try {
      await api('POST', '/api/scenarios/' + encodeURIComponent(scenarioName) + '/vars', {
        vars: {},
        add: [{ name, value, comment }],
        version: state.current ? state.current.version : undefined,
      });
      if (scenarioName !== state.currentName || token !== state.viewToken) return;
      byId('add-var-name').value = '';
      byId('add-var-value').value = '';
      byId('add-var-comment').value = '';
      showAddVarPanel(false);
      toast('Переменная добавлена: ' + name, true);
      await loadScenarioDetail();
      if (scenarioName !== state.currentName || token !== state.viewToken || !state.current) return;
      for (const [varName, value] of Object.entries(formValues)) setFieldValue(varName, value);
    } catch (err) {
      if (scenarioName === state.currentName && token === state.viewToken) toast(err.message);
    } finally {
      button.disabled = false;
    }
  }

  async function loadLogs() {
    if (!state.currentName) return;
    const name = state.currentName;
    const token = state.viewToken;
    let data = { logs: [] };
    try {
      data = await api('GET', '/api/scenarios/' + encodeURIComponent(name) + '/logs');
    } catch (err) {
      if (name === state.currentName && token === state.viewToken) toast(err.message);
    }
    if (name !== state.currentName || token !== state.viewToken || !state.currentName) return;
    state.logs.list = data.logs || [];
    renderLogList();
    const list = state.logs.list;
    if (list.length === 0) {
      state.logs.active = null;
      byId('log-title').textContent = 'Логов пока нет';
      byId('log-timeline').innerHTML = '';
      byId('log-raw').textContent = '';
      return;
    }
    const keep = list.find((item) => item.file === state.logs.active);
    const target = keep || list[0];
    if (target) await selectLog(target.file);
  }

  function renderLogList() {
    const list = byId('log-list');
    list.innerHTML = '';
    if (state.logs.list.length === 0) {
      const empty = document.createElement('div');
      empty.className = 'text-secondary small';
      empty.textContent = 'Логов пока нет';
      list.appendChild(empty);
      return;
    }
    for (const item of state.logs.list) {
      const li = document.createElement('button');
      li.type = 'button';
      li.className = 'list-group-item list-group-item-action log-item text-start';
      li.dataset.file = item.file;
      if (item.file === state.logs.active) li.classList.add('active');
      const badgeStatus = item.status === 'success' ? 'done' : item.status === 'canceled' ? 'stopped' : item.status;
      li.innerHTML = '<div class="text-truncate small fw-semibold">' + esc(item.file) + '</div>' +
        '<div class="small text-secondary mt-1"><span class="badge ' + badgeClass(badgeStatus) + '">' +
        esc(item.status) + '</span> ' + esc(item.time) + '</div>';
      li.addEventListener('click', () => selectLog(item.file));
      list.appendChild(li);
    }
  }

  async function selectLog(file) {
    state.logs.token += 1;
    const token = state.logs.token;
    state.logs.active = file;
    renderLogList();
    byId('log-title').textContent = file;
    byId('log-timeline').innerHTML = '';
    byId('log-raw').textContent = '';
    const base = '/api/scenarios/' + encodeURIComponent(state.currentName) + '/logs/' + encodeURIComponent(file);
    let text;
    try {
      text = await fetchText(base);
    } catch (err) {
      if (token === state.logs.token) toast(err.message);
      return;
    }
    if (token !== state.logs.token || !state.currentName) return;
    let eventsText;
    try {
      eventsText = await fetchText(base + '/events');
    } catch (err) {
      if (token === state.logs.token) toast(err.message);
      return;
    }
    if (token !== state.logs.token || !state.currentName) return;
    const allLines = eventsText.split('\n').filter((line) => line.trim());
    const truncated = allLines.length > MAX_LOG_LINES;
    const lines = truncated ? allLines.slice(-MAX_LOG_LINES) : allLines;
    state.logs.text = text;
    const logState = newRunState();
    logState.active = false;
    for (const line of lines) {
      let ev;
      try { ev = JSON.parse(line); } catch (_) { continue; }
      applyEvent(logState, ev, false);
    }
    renderTimeline(byId('log-timeline'), logState);
    byId('log-raw').textContent = rawLogText(state.logs.text, truncated, allLines.length);
    applyLogViewMode();
  }

  function rawLogText(text, truncated, totalEvents) {
    if (!truncated) return text;
    return '// в логе больше ' + MAX_LOG_LINES + ' событий (всего ' + totalEvents + '), таймлайн показан последними\n' + text;
  }

  function applyLogViewMode() {
    const raw = byId('log-raw-toggle').checked;
    byId('log-timeline').classList.toggle('d-none', raw);
    byId('log-raw').classList.toggle('d-none', !raw);
  }

  function showImport() {
    state.viewToken += 1;
    closeEventSource();
    byId('view-scenario').classList.add('d-none');
    byId('view-new').classList.add('d-none');
    byId('main-empty').classList.add('d-none');
    byId('view-import').classList.remove('d-none');
    document.querySelectorAll('#scenario-list .list-group-item').forEach((li) => li.classList.remove('active'));
  }

  function showNewScenario() {
    state.viewToken += 1;
    closeEventSource();
    byId('view-scenario').classList.add('d-none');
    byId('view-import').classList.add('d-none');
    byId('main-empty').classList.add('d-none');
    byId('view-new').classList.remove('d-none');
    byId('new-name').value = '';
    const ta = byId('new-yaml-input');
    ta.value = DEFAULT_SCENARIO_YAML;
    ta.dispatchEvent(new Event('input'));
    byId('new-name').focus();
    document.querySelectorAll('#scenario-list .list-group-item').forEach((li) => li.classList.remove('active'));
  }

  async function createScenario() {
    const name = byId('new-name').value.trim();
    const yaml = byId('new-yaml-input').value;
    if (!name) {
      toast('Укажите имя сценария');
      return;
    }
    if (state.scenarios.some((item) => item.name === name)) {
      toast('Сценарий уже существует: ' + name);
      return;
    }
    const button = byId('btn-create-scenario');
    button.disabled = true;
    try {
      await api('POST', '/api/scenarios', { name, yaml });
      toast('Сценарий создан: ' + name, true);
      await loadScenarios();
      await selectScenario(name);
    } catch (err) {
      toast(err.message);
    } finally {
      button.disabled = false;
    }
  }

  async function cancelNewScenario() {
    byId('view-new').classList.add('d-none');
    if (state.currentName) {
      byId('view-scenario').classList.remove('d-none');
      renderScenarioList();
      return;
    }
    await loadScenarios(true);
  }

  async function parseCurl(resetRoles) {
    const curl = byId('curl-input').value.trim();
    if (!curl) {
      toast('Вставьте команду curl');
      return false;
    }
    state.import.token += 1;
    const token = state.import.token;
    const viewToken = state.viewToken;
    if (resetRoles) {
      state.import.roles = {};
      byId('import-result').classList.add('d-none');
      byId('import-name').value = '';
    }
    try {
      const resp = await api('POST', '/api/import/curl', { curl, roles: state.import.roles });
      if (token !== state.import.token || viewToken !== state.viewToken) return false;
      state.import.fields = resp.fields || [];
      state.import.yaml = resp.yaml || '';
      renderImportResult();
      return true;
    } catch (err) {
      if (token === state.import.token && viewToken === state.viewToken) toast(err.message);
      return false;
    }
  }

  function renderImportResult() {
    byId('import-result').classList.remove('d-none');
    const body = byId('fields-body');
    body.innerHTML = '';
    const roleLabels = { hardcode: 'хардкод', input: 'ввод', random: 'рандом' };
    for (const field of state.import.fields) {
      const tr = document.createElement('tr');
      tr.dataset.field = field.id;
      tr.innerHTML = '<td title="' + esc(field.hint || '') + '"><code>' + esc(field.name) + '</code></td>' +
        '<td><code>' + esc(field.value) + '</code></td>' +
        '<td><code>' + esc(field.var_name) + '</code></td>';

      const td = document.createElement('td');
      const select = document.createElement('select');
      select.className = 'form-select form-select-sm';
      select.dataset.field = field.id;
      for (const role of ['hardcode', 'input', 'random']) {
        const opt = document.createElement('option');
        opt.value = role;
        opt.textContent = roleLabels[role];
        if (role === field.role) opt.selected = true;
        select.appendChild(opt);
      }
      select.addEventListener('change', async () => {
        const previous = field.role;
        state.import.roles[field.id] = select.value;
        const ok = await parseCurl(false);
        if (!ok) {
          select.value = previous;
          delete state.import.roles[field.id];
        }
      });
      td.appendChild(select);
      tr.appendChild(td);
      body.appendChild(tr);
    }
    byId('import-yaml').value = state.import.yaml;
  }

  async function saveImport() {
    const name = byId('import-name').value.trim();
    const yaml = byId('import-yaml').value;
    if (!name) {
      toast('Укажите имя сценария');
      return;
    }
    try {
      await api('POST', '/api/scenarios', { name, yaml });
      toast('Сценарий сохранён: ' + name, true);
      await loadScenarios();
      byId('view-import').classList.add('d-none');
      await selectScenario(name);
    } catch (err) {
      toast(err.message);
    }
  }

  function init() {
    byId('btn-refresh').addEventListener('click', () => loadScenarios());
    byId('btn-import').addEventListener('click', showImport);
    byId('btn-new').addEventListener('click', showNewScenario);
    byId('btn-create-scenario').addEventListener('click', createScenario);
    byId('btn-new-cancel').addEventListener('click', cancelNewScenario);
    bindCodeHighlight(byId('new-yaml-input'), byId('new-yaml-highlight'), highlightYAML);
    byId('tab-run').addEventListener('click', () => switchTab('run'));
    byId('tab-logs').addEventListener('click', () => switchTab('logs'));
    byId('tab-editor').addEventListener('click', () => switchTab('editor'));
    byId('btn-add-var').addEventListener('click', () => showAddVarPanel(byId('add-var-panel').classList.contains('d-none')));
    byId('btn-add-separator').addEventListener('click', addSeparator);
    byId('btn-add-var-cancel').addEventListener('click', () => showAddVarPanel(false));
    byId('add-var-form').addEventListener('submit', submitAddVar);
    byId('btn-add-step').addEventListener('click', addEditorStep);
    byId('btn-save-editor').addEventListener('click', saveEditor);
    byId('btn-reload-editor').addEventListener('click', reloadEditor);
    byId('btn-run').addEventListener('click', () => startRun(false));
    byId('btn-run-step').addEventListener('click', () => startRun(true));
    byId('btn-next').addEventListener('click', nextStep);
    byId('btn-save-vars').addEventListener('click', saveVars);
    byId('vars-form').addEventListener('submit', (event) => event.preventDefault());
    byId('btn-cancel').addEventListener('click', cancelRun);
    byId('log-raw-toggle').addEventListener('change', applyLogViewMode);
    byId('confirm-ok').addEventListener('click', () => closeConfirm(true));
    byId('confirm-cancel').addEventListener('click', () => closeConfirm(false));
    byId('confirm-modal').addEventListener('click', (event) => {
      if (event.target === byId('confirm-modal')) closeConfirm(false);
    });
    document.addEventListener('keydown', (event) => {
      if (event.key === 'Escape' && confirmResolver) closeConfirm(false);
    });
    byId('btn-parse-curl').addEventListener('click', () => parseCurl(true));
    byId('btn-save-import').addEventListener('click', saveImport);
    loadScenarios(true);
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', init);
  } else {
    init();
  }
})();
