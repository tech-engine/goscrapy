// Solve's side of the page, it reads and fills the widgets' documented fields, with the hooks or
// without them
({
  // the hooks' side, there with captcha.With
  hooks: window[Symbol.for('goscrapy.captcha')],

  // the tokens Solve gave or saw on the page, and the widgets without fields it answered
  seen: (window[Symbol.for('goscrapy.captcha.seen')] ??= new Set()),

  // the widgets' scripts ran
  loaded: {
    recaptcha: () => typeof window.grecaptcha?.render === 'function' || typeof window.grecaptcha?.enterprise?.render === 'function',
    hcaptcha: () => typeof window.hcaptcha?.render === 'function',
    turnstile: () => typeof window.turnstile?.render === 'function',
  },

  // widget finds a widget's element, its fields in the element or its form, and the token in them
  widget(xpath, fields) {
    const el = xpath ? document.evaluate(xpath, document, null, XPathResult.FIRST_ORDERED_NODE_TYPE, null).singleNodeValue : null;
    const holder = el?.closest('form') ?? el;
    const inputs = holder ? (fields ?? []).flatMap(name => [...holder.querySelectorAll(`[name="${CSS.escape(name)}"]`)]) : [];

    return {
      el,
      inputs,
      token: inputs.find(f => f.value)?.value ?? '',
    };
  },

  // status says a token is new, or done when Solve gave or saw it already
  status(token) {
    if (!token) return '';

    return this.seen.has(token) ? 'done' : 'solved';
  },

  // state is the page's document, the status of Find's widgets and of the hooks' captchas. A widget
  // is loading until its script renders it, or the page loads without its script.
  state(widgets) {
    return {
      doc: performance.timeOrigin,
      widgets: widgets.map(([xpath, fields, kind]) => {
        if (!xpath) return '';

        const w = this.widget(xpath, fields);
        if (!w.el) return 'gone';
        if (this.seen.has(w.el)) return 'done';
        if (w.token) return this.status(w.token);

        const loaded = this.loaded[kind]?.() ?? false;
        const complete = document.readyState === 'complete';
        if (!fields?.length) return loaded || complete ? '' : 'loading';

        return w.inputs.some(f => w.el.contains(f)) || (!loaded && complete) ? '' : 'loading';
      }),
      hooked: this.hooks?.captchas().map(({ token, ...c }) => ({ ...c, status: this.status(token) })) ?? null,
    };
  },

  // mark keeps the tokens on the page as seen, so a later Solve doesn't take them for new ones
  mark(widgets) {
    for (const [xpath, fields] of widgets) {
      const { token } = this.widget(xpath, fields);
      if (token) this.seen.add(token);
    }

    for (const { token } of this.hooks?.captchas() ?? []) {
      if (token) this.seen.add(token);
    }
  },

  // answer gives a widget the token. It says given, solved when the widget has a token of its own
  // by now, gone when the page dropped it, or nothing when the page has nowhere to take it.
  answer(doc, xpath, fields, callback, hook, token) {
    if (doc && doc !== performance.timeOrigin) return 'gone';

    const w = this.widget(xpath, fields);
    if (w.token && !this.seen.has(w.token)) {
      this.seen.add(w.token);
      return 'solved';
    }

    // the hooks call the page back
    if (hook) {
      const t = this.hooks?.answer(hook, token);
      if (!t) return 'gone';

      this.seen.add(t);
      if (t !== token) return 'solved';
    }
    this.seen.add(token);

    let given = !!hook;
    for (const f of w.inputs) {
      f.value = token;
      given = true;
    }

    // a form whose widget script didn't run, e.g. it's blocked, gets a field of ours
    const form = w.el?.closest('form');
    if (!w.inputs.length && form && fields?.length) {
      const f = document.createElement('input');
      f.type = 'hidden';
      f.name = fields[0];
      f.value = token;
      form.append(f);
      given = true;
    }

    const f = hook ? null : window[callback];
    if (typeof f === 'function') {
      setTimeout(() => f(token));
      given = true;
    }

    if (!fields?.length && w.el) this.seen.add(w.el);

    return given ? 'given' : '';
  },
})
