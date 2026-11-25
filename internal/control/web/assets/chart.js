'use strict';
// The bitrate chart. It is drawn by time instead of by sample, so the lines glide
// to the left continuously rather than jumping once a second; the vertical scale
// steps in 0.5 Mbps and eases when it changes; lines have round joins and ends.
//
// The line is straight between the samples with each corner rounded a little, so a
// corner depends only on the two segments next to it. The window's edges only cut
// the line off (they are not points on it), and the newest part is drawn only once
// the sample after it has arrived. Together that means nothing already drawn moves.
(function () {
  // Windows offered, in seconds. Only those the current stream has lasted are shown,
  // plus the whole stream.
  const STEPS = [60, 120, 300, 600, 1800, 3600, 7200, 14400];
  const HALF = 5e5; // 0.5 Mbps
  // Draw this far behind "now": the newest corner is only final once the sample
  // after it is in, and samples arrive about a second apart (plus some jitter).
  const DELAY = 2200;
  const ROUND = 0.3; // how much of each neighbouring segment a corner is rounded over (at most 0.5)

  const M = (LSR.chartMath = {
    STEPS,
    DELAY,
    // "5 minutes", "1 hour" for tooltips.
    words(sec) {
      const n = sec < 3600 ? sec / 60 : sec / 3600, u = sec < 3600 ? 'minute' : 'hour';
      return n + ' ' + u + (n === 1 ? '' : 's');
    },
    // The window to show: the one chosen (if the stream is long enough), else two
    // minutes, else the whole stream. null when no stream is running.
    pickZoom(opts, key) {
      if (!opts.length) return null;
      return opts.find((o) => o.key === key) || (key == null && opts.find((o) => o.key === '2m')) || opts[opts.length - 1];
    },
    labelOf(sec) { return sec < 3600 ? sec / 60 + 'm' : sec / 3600 + 'h'; },
    // The windows that can be shown for a stream that has run streamSec seconds.
    zoomOptions(streamSec) {
      const opts = STEPS.filter((s) => s <= streamSec).map((s) => ({ key: M.labelOf(s), seconds: s, label: M.labelOf(s) }));
      const last = opts.length ? opts[opts.length - 1].seconds : 0;
      if (streamSec > last) opts.push({ key: 'stream', seconds: Math.max(30, Math.floor(streamSec)), label: 'Stream' });
      return opts;
    },
    // The top of the scale: the biggest value rounded up to the next 0.5 Mbps (at least 2 Mbps).
    niceMax(maxBps) { return Math.max(4 * HALF, Math.ceil(maxBps / HALF) * HALF); },
    // Distance between labelled lines: 0.5, 1, 2, 5, 10 or 20 Mbps, so that there are about six.
    gridStep(maxBps) {
      for (const s of [0.5e6, 1e6, 2e6, 5e6, 10e6, 20e6]) if (maxBps / s <= 6) return s;
      return 50e6;
    },
    // The value of key at time t, between the two samples around it.
    valueAt(points, key, t) {
      if (!points.length) return 0;
      if (t <= points[0].t) return points[0][key];
      const last = points[points.length - 1];
      if (t >= last.t) return last[key];
      let lo = 0, hi = points.length - 1;
      while (hi - lo > 1) { const mid = (lo + hi) >> 1; if (points[mid].t <= t) lo = mid; else hi = mid; }
      const a = points[lo], b = points[hi];
      return a[key] + ((b[key] - a[key]) * (t - a.t)) / (b.t - a.t || 1);
    },
    // The relay's history answer as chart points.
    historyPoints(h) {
      const end = Date.parse(h.to);
      const n = h.inBps.length;
      return h.inBps.map((v, i) => ({ t: end - (n - 1 - i) * h.intervalSeconds * 1000, in: v, out: h.outBps[i] }));
    },
    // The line for one series as drawing commands in (time, value) space, covering
    // the samples that matter for [t0, tr] and a little more on each side (the
    // caller cuts it off). Each command depends only on the samples next to it, so
    // the same stretch of line always gets the same commands however the window
    // moves or whatever samples come later.
    outline(points, key, t0, tr, round = ROUND) {
      const n = points.length;
      if (!n) return [];
      let lo = 0, hi = n - 1;
      for (let i = 0; i < n; i++) if (points[i].t <= t0) lo = i; else break;
      for (let i = 0; i < n; i++) if (points[i].t >= tr) { hi = i; break; }
      lo = Math.max(0, lo - 1);
      const end = Math.min(n - 1, hi + 1);
      const P = points.slice(lo, end + 1).map((p) => ({ t: p.t, v: p[key] }));
      if (P.length === 1) return [{ op: 'M', t: P[0].t, v: P[0].v }];
      const mid = (a, b) => ({ t: (a.t + b.t) / 2, v: (a.v + b.v) / 2 });
      const toward = (a, b, f) => ({ t: a.t + (b.t - a.t) * f, v: a.v + (b.v - a.v) * f });
      const cmds = [{ op: 'M', ...(lo === 0 ? P[0] : mid(P[0], P[1])) }];
      for (let i = 1; i < P.length - 1; i++) {
        cmds.push({ op: 'L', ...toward(P[i], P[i - 1], round) });
        cmds.push({ op: 'Q', c: P[i], ...toward(P[i], P[i + 1], round) });
      }
      const last = P[P.length - 1];
      cmds.push({ op: 'L', ...(end === n - 1 ? last : mid(P[P.length - 2], last)) });
      return cmds;
    },
  });

  LSR.Chart = function Chart(canvas) {
    const self = this;
    self.canvas = canvas;
    self.points = [];
    self.windowMs = 120000;
    self.startMs = null; // when set, the window starts there and grows (the whole stream)
    self.max = 0;        // the scale in use (eases towards the wanted one)
    self.running = false;
    let last = 0;

    self.setPoints = (pts) => { self.points = pts.slice().sort((a, b) => a.t - b.t); };
    self.setWindow = (sec) => { self.windowMs = sec * 1000; };
    self.setStart = (ms) => { self.startMs = ms; };
    // A new live sample (about one a second).
    self.push = (t, inBps, outBps) => {
      self.points.push({ t, in: inBps, out: outBps });
      const keep = self.startMs != null ? self.startMs - 60000 : t - self.windowMs - 60000;
      let i = 0;
      while (i < self.points.length - 2 && self.points[i + 1].t < keep) i++;
      if (i > 0) self.points.splice(0, i);
    };

    function trace(g, cmds, X, Y) {
      for (const c of cmds) {
        if (c.op === 'M') g.moveTo(X(c.t), Y(c.v));
        else if (c.op === 'L') g.lineTo(X(c.t), Y(c.v));
        else g.quadraticCurveTo(X(c.c.t), Y(c.c.v), X(c.t), Y(c.v));
      }
    }

    self.draw = function draw(now) {
      const cv = self.canvas;
      const dpr = window.devicePixelRatio || 1;
      const W = cv.clientWidth, H = cv.clientHeight;
      if (!W || !H) return;
      if (cv.width !== Math.round(W * dpr) || cv.height !== Math.round(H * dpr)) { cv.width = Math.round(W * dpr); cv.height = Math.round(H * dpr); }
      const g = cv.getContext('2d');
      g.setTransform(dpr, 0, 0, dpr, 0, 0);
      g.clearRect(0, 0, W, H);
      const left = 34, right = 4, top = 8, bottom = 20;
      const pw = W - left - right, ph = H - top - bottom;
      const tr = now - DELAY;
      const windowMs = self.startMs != null ? Math.max(30000, tr - self.startMs) : self.windowMs;
      const t0 = tr - windowMs;

      // The scale follows the biggest value in view.
      let top2 = Math.max(M.valueAt(self.points, 'in', t0), M.valueAt(self.points, 'out', t0), M.valueAt(self.points, 'in', tr), M.valueAt(self.points, 'out', tr));
      for (const p of self.points) if (p.t > t0 && p.t < tr) top2 = Math.max(top2, p.in, p.out);
      const wanted = M.niceMax(top2);
      self.max = self.max ? self.max + (wanted - self.max) * 0.1 : wanted; // the scale glides too
      if (Math.abs(self.max - wanted) < 1e4) self.max = wanted;
      const max = self.max;
      const X = (t) => left + ((t - t0) / windowMs) * pw;
      const Y = (v) => top + ph - (v / max) * ph; // the plot area cuts off anything above

      // Rounded plot area; the lines are cut off by it, which is also what cuts them at the window's edges.
      g.save();
      g.beginPath();
      if (g.roundRect) g.roundRect(left, top, pw, ph, 10); else g.rect(left, top, pw, ph);
      g.clip();
      g.fillStyle = 'rgba(255, 255, 255, 0.02)';
      g.fillRect(left, top, pw, ph);

      // Lines every labelled step; the labels and the small 0.5 Mbps ticks sit on the left.
      const step = M.gridStep(max);
      g.strokeStyle = '#2a2a33';
      g.lineWidth = 1;
      for (let v = step; v < max; v += step) {
        const y = Math.round(Y(v)) + 0.5;
        g.beginPath(); g.moveTo(left, y); g.lineTo(left + pw, y); g.stroke();
      }
      const draw = (key, color, fill) => {
        const cmds = M.outline(self.points, key, t0, tr);
        if (!cmds.length) return;
        if (fill && cmds.length > 1) {
          const grad = g.createLinearGradient(0, top, 0, top + ph);
          grad.addColorStop(0, fill); grad.addColorStop(1, 'rgba(0, 0, 0, 0)');
          g.beginPath(); trace(g, cmds, X, Y);
          g.lineTo(X(cmds[cmds.length - 1].t), top + ph); g.lineTo(X(cmds[0].t), top + ph); g.closePath();
          g.fillStyle = grad; g.fill();
        }
        g.beginPath(); trace(g, cmds, X, Y);
        g.strokeStyle = color; g.lineWidth = 2.5; g.lineJoin = 'round'; g.lineCap = 'round'; g.stroke();
      };
      draw('out', '#6cc4f5', 'rgba(108, 196, 245, 0.16)');
      draw('in', '#9146ff', null);
      g.restore();

      // Labels and ticks outside the rounded area.
      g.fillStyle = '#9a9aa8';
      g.strokeStyle = '#3a3a46';
      g.font = '10px "Segoe UI Variable", "Segoe UI", system-ui, sans-serif';
      g.textBaseline = 'middle';
      for (let v = HALF; v < max; v += HALF) {
        const y = Math.round(Y(v)) + 0.5;
        g.beginPath(); g.moveTo(left - 4, y); g.lineTo(left - 1, y); g.stroke();
      }
      g.textAlign = 'right';
      for (let v = step; v < max; v += step) g.fillText(String(v / 1e6), left - 7, Y(v));
      g.fillText('0', left - 7, Y(0) - 1);
      g.textBaseline = 'alphabetic';
      g.textAlign = 'left';
      const sec = windowMs / 1000;
      g.fillText('-' + (sec >= 3600 ? (sec / 3600).toFixed(sec % 3600 ? 1 : 0) + ' h' : sec >= 60 ? Math.round(sec / 60) + ' min' : Math.round(sec) + ' s'), left, H - 4);
      g.textAlign = 'right';
      g.fillText('now', left + pw, H - 4);
    };

    // Animation: about 30 frames a second, only while the chart can be seen.
    function loop() {
      if (!self.running) return;
      const now = Date.now();
      if (!document.hidden && cvVisible() && now - last >= 33) { last = now; self.draw(now); }
      if (document.hidden || !cvVisible()) setTimeout(loop, 400); else requestAnimationFrame(loop);
    }
    function cvVisible() { return !!self.canvas.offsetParent; }
    self.start = () => { if (!self.running) { self.running = true; loop(); } };
    self.stop = () => { self.running = false; };
  };
})();
