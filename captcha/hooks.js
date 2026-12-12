// hooks the documented render, execute, getResponse, reset and remove of reCAPTCHA, hCaptcha and
// Turnstile, so Solve also finds the captchas a page sets up in its own js, and gives them their
// tokens the way the page waits for them
(() => {
  // the vendors' widgets live in iframes of their own
  if (window.top !== window) return;

  // the captchas the page set up in js, by id
  const captchas = new Map();
  let lastID = 0;
  // the funcs already wrapped
  const wrapped = new WeakSet();
  // the widgets of each vendor's api
  const apis = new WeakMap();

  // safe runs f, the page's own js mustn't see our errors
  const safe = f => {
    try {
      return f();
    } catch {}
  };

  // obj is v if it's an object, a global the page set to something else isn't an api
  const obj = v => (typeof v === 'object' ? v : null);

  // call calls f, or the global func f names
  const call = (f, ...args) => {
    if (typeof f === 'string') f = window[f];
    if (typeof f === 'function') return f(...args);
  };

  // later calls back the way the widgets do, after the current js
  const later = (f, ...args) => setTimeout(() => call(f, ...args));

  // element finds a container given as an element, an id or a selector
  const element = c => {
    if (c instanceof Element) return c;
    if (typeof c !== 'string') return null;

    return safe(() => document.getElementById(c) ?? document.querySelector(c)) ?? null;
  };

  // bound says the widget is on a button, a click runs it
  const bound = el => !!el?.matches('button, input');

  // xpath is the element's path, the way Find gives a widget's Element
  const xpath = el => {
    let path = '';
    for (; el; el = el.parentElement) {
      let i = 1;
      for (let s = el.previousElementSibling; s; s = s.previousElementSibling) {
        if (s.localName === el.localName) i++;
      }
      path = `/${el.localName}[${i}]${path}`;
    }

    return path;
  };

  // captcha is a captcha waiting for a token, give gives it one and calls the page back
  const captcha = (kind, data, el, callback) => {
    const c = {
      kind,
      data,
      el,
      callback,
      given: '',
      // execute's promises waiting for the token
      waiting: [],
      // the token, Solve's or the widget's own
      token: () => c.given,
      give(token) {
        c.given = token;
        later(callback, token);
        c.waiting.splice(0).forEach(resolve => resolve(token));
      },
    };

    return c;
  };

  // add keeps c until the page removes it
  const add = c => {
    c.id = ++lastID;
    captchas.set(c.id, c);

    return c;
  };

  // wrap replaces api[name] with hook(the original), once
  const wrap = (api, name, hook) => {
    const f = api[name];
    if (typeof f !== 'function' || wrapped.has(f)) return;

    api[name] = hook(f);
    wrapped.add(api[name]);
  };

  // widgets wraps the render, getResponse, reset and remove of a vendor's api, so the widgets the
  // page renders in js wait for a token. data is a widget's task data from its params.
  const widgets = (api, kind, data) => {
    let list = apis.get(api);
    if (!list) apis.set(api, (list = []));

    // find finds a widget by its id or container, the first one when it's left out
    const find = c => {
      if (c === undefined) return list[0];

      const el = element(c);
      return list.find(w => w.widget === c || (el && w.el === el));
    };

    wrap(api, 'render', render => function (c, p, ...rest) {
      const el = element(c);
      // the widgets read their container's data-* too
      const q = { ...el?.dataset, ...p };
      const w = captcha(kind, data(q, el), el, q.callback);
      w.token = () => w.given || safe(() => api.getResponse?.(w.widget)) || '';

      // once Solve gave its token, the widget passing by itself doesn't call the page back again
      const callback = token => {
        if (!w.given) return call(q.callback, token);
      };

      w.widget = render.call(this, c, { ...p, callback }, ...rest);
      if (w.widget !== undefined) list.push(add(w));

      return w.widget;
    });

    wrap(api, 'getResponse', getResponse => function (c, ...rest) {
      return find(c)?.given || getResponse.call(this, c, ...rest);
    });

    wrap(api, 'reset', reset => function (c, ...rest) {
      const w = find(c);
      if (w) w.given = '';

      return reset.call(this, c, ...rest);
    });

    wrap(api, 'remove', remove => function (c, ...rest) {
      const w = find(c);
      if (w) {
        captchas.delete(w.id);
        list.splice(list.indexOf(w), 1);
      }

      return remove.call(this, c, ...rest);
    });

    return find;
  };

  const recaptcha = (api, enterprise) => {
    const find = widgets(api, 'recaptcha', (q, el) => ({
      sitekey: q.sitekey,
      action: q.action,
      size: q.size,
      bound: bound(el),
      enterprise,
    }));

    wrap(api, 'execute', execute => {
      // v3's tokens waiting for Solve by site key and action, the page asking again waits for the
      // same one
      const pending = new Map();

      return function (id, opts, ...rest) {
        // v3 passes its site key and an action, and waits for the token
        if (typeof id === 'string') {
          const action = opts?.action ?? '';
          const key = `${id} ${action}`;

          let c = pending.get(key);
          if (!c) {
            c = add(captcha('recaptcha', { sitekey: id, action, v3: true, enterprise }, null));
            pending.set(key, c);

            const give = c.give;
            c.give = token => {
              pending.delete(key);
              captchas.delete(c.id);
              give(token);
            };
          }

          return new Promise(resolve => c.waiting.push(resolve));
        }

        // a widget with Solve's token calls the page back with it, else it runs
        const w = find(id);
        if (w?.given) {
          later(w.callback, w.given);
          return;
        }

        return execute.call(this, id, opts, ...rest);
      };
    });
  };

  const hcaptcha = api => {
    const find = widgets(api, 'hcaptcha', (q, el) => ({
      sitekey: q.sitekey,
      size: q.size,
      bound: bound(el),
    }));

    wrap(api, 'execute', execute => function (...args) {
      // it takes the widget's id, the options or both
      const [id, opts] = obj(args[0]) ? [undefined, args[0]] : args;
      const w = find(id);
      if (!w) return execute.apply(this, args);

      // with async it returns a promise of the token, the widget's own or Solve's
      if (opts?.async) {
        return new Promise(resolve => {
          const answer = token => resolve({ response: token, key: '' });
          if (w.given) return answer(w.given);

          w.waiting.push(answer);
          // a challenge closed by the page waits for Solve
          execute.apply(this, args)?.then?.(resolve, () => {});
        });
      }

      if (w.given) {
        later(w.callback, w.given);
        return;
      }

      return execute.apply(this, args);
    });
  };

  const turnstile = api => {
    const find = widgets(api, 'turnstile', q => ({
      sitekey: q.sitekey,
      action: q.action,
      cdata: q.cData ?? q.cdata,
      pagedata: q.chlPageData,
      field_name: q['response-field-name'] ?? q.responseFieldName,
      no_field: String(q['response-field'] ?? q.responseField) === 'false',
    }));

    wrap(api, 'execute', execute => function (c, ...rest) {
      const w = find(c);
      if (w?.given) {
        later(w.callback, w.given);
        return;
      }

      return execute.call(this, c, ...rest);
    });
  };

  let grecaptcha;

  const hook = () => safe(() => {
    // hCaptcha's grecaptcha is the hcaptcha object
    const h = obj(window.hcaptcha);
    if (h) hcaptcha(h);

    const g = obj(grecaptcha);
    if (g && g !== h) {
      recaptcha(g, false);

      const e = obj(g.enterprise);
      if (e) recaptcha(e, true);
    }

    const t = obj(window.turnstile);
    if (t) turnstile(t);
  });

  // reCAPTCHA calls the page back while its script runs, so its api is hooked as the page reads it
  Object.defineProperty(window, 'grecaptcha', {
    configurable: true,
    get() {
      hook();
      return grecaptcha;
    },
    set(v) {
      grecaptcha = v;
    },
  });

  // hCaptcha and Turnstile call the page back after their script loads, Turnstile won't load if
  // its global is there before it
  document.addEventListener('load', ev => {
    if (ev.target instanceof HTMLScriptElement) hook();
  }, true);

  window[Symbol.for('goscrapy.captcha')] = {
    // captchas lists the captchas set up in js that are still on the page, with their token
    captchas: () => [...captchas.values()].filter(c => c.el?.isConnected ?? true).map(c => ({
      id: c.id,
      kind: c.kind,
      data: c.data,
      element: xpath(c.el),
      token: c.token(),
    })),

    // answer gives a captcha the token unless it has one by now, it returns the captcha's token,
    // none when the page removed it
    answer(id, token) {
      const c = captchas.get(id);
      if (!c || c.el?.isConnected === false) return '';

      const own = c.token();
      if (own) return own;

      c.give(token);

      return token;
    },
  };
})();
