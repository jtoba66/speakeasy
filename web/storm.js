// The page background: a rainforest at night in the rain, with lightning
// about every 7 seconds and, when the visitor turns it on, the sound of rain
// and thunder. Everything is drawn and synthesized here: no image or audio
// files. With reduced motion asked for, the scene is drawn once, still, and
// never flashes. The animation and the sound pause while the tab is hidden.
(() => {
  const canvas = document.getElementById("storm");
  if (!canvas || !canvas.getContext) return;
  const ctx = canvas.getContext("2d");
  const still = matchMedia("(prefers-reduced-motion: reduce)").matches;
  const EVERY = 7000; // ms between strikes, varied by up to JITTER either way
  const JITTER = 1200;

  // A seeded random source, so the forest is the same on every visit.
  function rng(seed) {
    return () => {
      seed = (seed + 0x6d2b79f5) | 0;
      let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
      t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
    };
  }

  let W = 0, H = 0, dpr = 1, layers = [], drops = [];

  // A crown as a cluster of small lumps, wider than tall, so it reads as
  // foliage rather than a ball.
  function crown(g, r, x, y, rad, lumps, flat = 0.6) {
    for (let k = 0; k < lumps; k++) {
      const a = r() * Math.PI * 2, d = Math.sqrt(r());
      g.beginPath();
      g.arc(x + Math.cos(a) * d * rad, y + Math.sin(a) * d * rad * flat, rad * (0.22 + r() * 0.28), 0, Math.PI * 2);
      g.fill();
    }
  }

  // One band of trees: a canopy of overlapping crowns along a skyline, tall
  // emergent trees above it, trunks below. Nearer bands are darker and larger.
  function treeLayer(seed, color, top, size, emergents) {
    const c = document.createElement("canvas");
    c.width = W * dpr; c.height = H * dpr;
    const g = c.getContext("2d");
    g.scale(dpr, dpr);
    g.fillStyle = color;
    const r = rng(seed);
    const base = H * top;
    g.fillRect(0, base + size * 0.6, W, H);
    for (let x = -size; x < W + size; x += size * (0.5 + r() * 0.5)) {
      const y = base + (r() - 0.5) * size * 0.8;
      const rad = size * (0.45 + r() * 0.55);
      g.fillRect(x - rad * 0.08, y, rad * 0.16, H - y);
      crown(g, r, x, y, rad, 12);
    }
    for (let i = 0; i < emergents; i++) {
      const x = r() * W;
      const y = base - size * (1.2 + r() * 1.6);
      const rad = size * (0.6 + r() * 0.5);
      g.fillRect(x - rad * 0.06, y, rad * 0.12, H - y);
      crown(g, r, x, y, rad * 1.1, 18, 0.45);
    }
    return c;
  }

  // The nearest band: palm fronds and ferns from the bottom corners, an
  // overhanging canopy along the top and vines hanging from it.
  function nearLayer(seed, color) {
    const c = document.createElement("canvas");
    c.width = W * dpr; c.height = H * dpr;
    const g = c.getContext("2d");
    g.scale(dpr, dpr);
    const r = rng(seed);
    g.fillStyle = color; g.strokeStyle = color; g.lineCap = "round";
    const s = Math.max(W, H);
    for (let x = -s * 0.05; x < W + s * 0.05; x += s * (0.03 + r() * 0.04)) {
      g.beginPath();
      g.arc(x, -s * 0.02 + r() * s * 0.03, s * (0.03 + r() * 0.04), 0, Math.PI * 2);
      g.fill();
    }
    for (let i = 0; i < Math.round(W / 70); i++) {
      const x = r() * W, len = H * (0.06 + r() * 0.22), sway = (r() - 0.5) * 30;
      g.lineWidth = 1 + r() * 1.2;
      g.beginPath(); g.moveTo(x, 0); g.quadraticCurveTo(x + sway, len / 2, x + sway * 0.4, len); g.stroke();
      for (let k = 0.2; k < 1; k += 0.12 + r() * 0.1) {
        g.beginPath(); g.ellipse(x + sway * k * 0.8 + (r() - 0.5) * 6, len * k, 2.5 + r() * 2, 1.2 + r(), r() * 3, 0, Math.PI * 2); g.fill();
      }
    }
    const frond = (x, y, angle, len) => {
      const ex = x + Math.cos(angle) * len, ey = y + Math.sin(angle) * len;
      const cx = x + Math.cos(angle) * len * 0.5, cy = y + Math.sin(angle) * len * 0.5 - len * 0.25;
      g.lineWidth = 2.5;
      g.beginPath(); g.moveTo(x, y); g.quadraticCurveTo(cx, cy, ex, ey); g.stroke();
      for (let t = 0.1; t < 1; t += 0.07) {
        const px = (1 - t) * (1 - t) * x + 2 * (1 - t) * t * cx + t * t * ex;
        const py = (1 - t) * (1 - t) * y + 2 * (1 - t) * t * cy + t * t * ey;
        const l = len * 0.22 * (1 - t * 0.6);
        g.lineWidth = 2;
        g.beginPath(); g.moveTo(px, py); g.lineTo(px + Math.cos(angle - 1.2) * l, py + Math.sin(angle - 1.2) * l + l * 0.4); g.stroke();
        g.beginPath(); g.moveTo(px, py); g.lineTo(px + Math.cos(angle + 1.2) * l, py + Math.sin(angle + 1.2) * l + l * 0.4); g.stroke();
      }
    };
    const clump = (x, dir) => {
      for (let i = 0; i < 9; i++) frond(x, H + 10, -Math.PI / 2 + dir * (0.15 + i * 0.16) + (r() - 0.5) * 0.15, H * (0.22 + r() * 0.16));
    };
    clump(W * 0.02, 1); clump(W * 0.98, -1);
    if (W > 700) { clump(W * 0.16, 1); clump(W * 0.84, -1); }
    return c;
  }

  function build() {
    dpr = Math.min(window.devicePixelRatio || 1, 1.5);
    W = innerWidth; H = innerHeight;
    canvas.width = W * dpr; canvas.height = H * dpr;
    const u = Math.max(28, Math.min(W, H) / 12);
    layers = [
      treeLayer(11, "#16231c", 0.52, u * 0.7, 6),
      treeLayer(23, "#111b16", 0.64, u, 4),
      treeLayer(37, "#0b130f", 0.78, u * 1.4, 2),
      nearLayer(41, "#070d0a"),
    ];
    const r = rng(7);
    drops = Array.from({ length: Math.min(420, Math.round((W * H) / 6500)) }, () => newDrop(r, true));
  }
  function newDrop(r, anywhere) {
    const z = r(); // 0 far, 1 near
    return { x: r() * (W + 200) - 100, y: anywhere ? r() * H : -20 - r() * 100, z, len: 8 + z * 16, v: 9 + z * 11 };
  }

  // Lightning: a flash of the sky (two quick pulses, sometimes a third, never
  // more than three in a second) and, on most strikes, a bolt in the distance.
  let next = performance.now() + 2500, flashAt = -1e9, pulses = [], bolt = null;
  function strike(now) {
    flashAt = now;
    pulses = [[0, 1, 110], [170, 0.65, 260]];
    if (Math.random() < 0.3) pulses.push([430, 0.4, 320]);
    bolt = Math.random() < 0.75 ? makeBolt() : null;
    next = now + EVERY + (Math.random() * 2 - 1) * JITTER;
    const distance = 0.3 + Math.random() * 0.7; // 0 overhead, 1 far away
    Storm.thunder(distance);
  }
  function makeBolt() {
    const pts = [];
    let x = W * (0.15 + Math.random() * 0.7), y = 0;
    let end = H * (0.35 + Math.random() * 0.2);
    if (painted) { // inside the door opening, from the top of the arch down
      const l = (fit.x + DOOR.left * fit.s) / dpr, r = (fit.x + DOOR.right * fit.s) / dpr;
      const top = (fit.y + DOOR.top * fit.s) / dpr, bottom = (fit.y + DOOR.bottom * fit.s) / dpr;
      x = l + (r - l) * (0.2 + Math.random() * 0.6); y = top;
      end = top + (bottom - top) * (0.3 + Math.random() * 0.25);
    }
    pts.push([x, y]);
    while (y < end) { y += 10 + Math.random() * 22; x += (Math.random() - 0.5) * 34; pts.push([x, y]); }
    const branch = pts.slice(2 + Math.floor(Math.random() * 3));
    const br = [branch[0]];
    let [bx, by] = branch[0];
    for (let i = 0; i < 6; i++) { by += 8 + Math.random() * 14; bx += 6 + Math.random() * 16; br.push([bx, by]); }
    return [pts, br];
  }
  function flashLevel(now) {
    const t = now - flashAt;
    let f = 0;
    for (const [at, peak, len] of pulses) if (t >= at && t < at + len) f = Math.max(f, peak * (1 - (t - at) / len));
    return f;
  }

  // The view from the speakeasy's door into the forest (assets/doorway.jpg).
  // Rain and lightning happen outside only, inside the door opening (DOOR, in
  // the image's own pixels); a strike floods the opening with cold light and
  // spills a little into the room. Until the image loads, or if it cannot,
  // the drawn forest below stands in.
  const painting = new Image();
  const DOOR = { left: 70, right: 1588, top: 22, bottom: 878, round: 110 };
  let painted = false, fit = { x: 0, y: 0, s: 1 };
  painting.onload = () => { painted = true; if (still) frame(performance.now()); };
  painting.src = "assets/doorway.jpg";
  function doorPath() {
    const X = (x) => fit.x + x * fit.s, Y = (y) => fit.y + y * fit.s;
    const r = DOOR.round * fit.s;
    ctx.beginPath();
    ctx.moveTo(X(DOOR.left), Y(DOOR.bottom));
    ctx.lineTo(X(DOOR.left), Y(DOOR.top) + r);
    ctx.arcTo(X(DOOR.left), Y(DOOR.top), X(DOOR.left) + r, Y(DOOR.top), r);
    ctx.lineTo(X(DOOR.right) - r, Y(DOOR.top));
    ctx.arcTo(X(DOOR.right), Y(DOOR.top), X(DOOR.right), Y(DOOR.top) + r, r);
    ctx.lineTo(X(DOOR.right), Y(DOOR.bottom));
    ctx.closePath();
  }
  function drawPainting(f) {
    const s = Math.max(W / painting.width, H / painting.height) * dpr;
    fit = { s, x: (W * dpr - painting.width * s) / 2, y: (H * dpr - painting.height * s) / 2 };
    ctx.drawImage(painting, fit.x, fit.y, painting.width * s, painting.height * s);
    ctx.fillStyle = `rgba(6, 10, 8, ${0.18 * (1 - f)})`;
    ctx.fillRect(0, 0, W * dpr, H * dpr);
    if (f > 0) {
      ctx.fillStyle = `rgba(190, 214, 204, ${0.05 * f})`; ctx.fillRect(0, 0, W * dpr, H * dpr);
      ctx.save(); doorPath(); ctx.clip();
      ctx.fillStyle = `rgba(200, 224, 214, ${0.32 * f})`; ctx.fillRect(0, 0, W * dpr, H * dpr);
      ctx.restore();
    }
  }
  function drawBolt(now, f) {
    if (!bolt || now - flashAt >= 520) return;
    ctx.save(); ctx.scale(dpr, dpr);
    ctx.strokeStyle = `rgba(236, 232, 214, ${0.85 * Math.max(f, 0.15)})`;
    ctx.shadowColor = "rgba(214, 226, 218, 0.8)"; ctx.shadowBlur = 14; ctx.lineJoin = "round";
    bolt.forEach((line, i) => {
      ctx.lineWidth = i ? 0.8 : 1.6;
      ctx.beginPath(); line.forEach(([x, y], k) => (k ? ctx.lineTo(x, y) : ctx.moveTo(x, y))); ctx.stroke();
    });
    ctx.restore();
  }

  function frame(now) {
    if (!still && now >= next) strike(now);
    const f = still ? 0 : flashLevel(now);
    ctx.setTransform(1, 0, 0, 1, 0, 0);
    if (painted) {
      drawPainting(f);
      ctx.save(); doorPath(); ctx.clip(); drawBolt(now, f); drawRain(f); ctx.restore();
      return loop();
    }
    const sky = ctx.createLinearGradient(0, 0, 0, H * dpr);
    sky.addColorStop(0, "#0a100e"); sky.addColorStop(1, "#0e1512");
    ctx.fillStyle = sky; ctx.fillRect(0, 0, W * dpr, H * dpr);
    if (f > 0) {
      const glow = ctx.createRadialGradient(W * dpr * 0.5, 0, 0, W * dpr * 0.5, 0, Math.max(W, H) * dpr);
      glow.addColorStop(0, `rgba(214, 226, 218, ${0.42 * f})`); glow.addColorStop(1, `rgba(214, 226, 218, ${0.08 * f})`);
      ctx.fillStyle = glow; ctx.fillRect(0, 0, W * dpr, H * dpr);
    }
    ctx.drawImage(layers[0], 0, 0);
    drawBolt(now, f);
    // Mist in front of each band, so the forest fades with distance.
    for (let i = 1; i < layers.length; i++) {
      const mist = ctx.createLinearGradient(0, H * dpr * 0.35, 0, H * dpr);
      mist.addColorStop(0, "rgba(16, 24, 20, 0)"); mist.addColorStop(1, `rgba(16, 24, 20, ${0.32 + f * 0.1})`);
      ctx.fillStyle = mist; ctx.fillRect(0, 0, W * dpr, H * dpr);
      ctx.drawImage(layers[i], 0, 0);
    }
    if (f > 0) { ctx.fillStyle = `rgba(190, 210, 198, ${0.08 * f})`; ctx.fillRect(0, 0, W * dpr, H * dpr); }
    drawRain(f);
    loop();
  }
  function drawRain(f) {
    ctx.save(); ctx.scale(dpr, dpr); ctx.lineCap = "round";
    const r = Math.random;
    for (const d of drops) {
      ctx.strokeStyle = `rgba(200, 216, 206, ${0.07 + d.z * 0.16 + f * 0.2})`;
      ctx.lineWidth = 0.6 + d.z * 0.6;
      ctx.beginPath(); ctx.moveTo(d.x, d.y); ctx.lineTo(d.x - d.len * 0.22, d.y + d.len); ctx.stroke();
      if (!still) {
        d.y += d.v; d.x -= d.v * 0.22;
        if (d.y > H + 20 || d.x < -120) Object.assign(d, newDrop(r, false));
      }
    }
    ctx.restore();
  }
  function loop() { if (!still && !document.hidden) raf = requestAnimationFrame(frame); }

  let raf = 0, resizeTimer = 0;
  function start() { cancelAnimationFrame(raf); raf = requestAnimationFrame(frame); }
  addEventListener("resize", () => { clearTimeout(resizeTimer); resizeTimer = setTimeout(() => { build(); start(); }, 150); });
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) { cancelAnimationFrame(raf); Storm.pause(); }
    else { next = Math.max(next, performance.now() + 1500); start(); Storm.resume(); }
  });

  // Rain and thunder, synthesized, off until the visitor turns it on.
  const btn = document.getElementById("sound");
  let ac = null, master = null, rainGain = null, on = localStorage.getItem("speakeasy:sound") === "on";

  // Noise shaped three ways: white (flat), pink (softer highs, like a
  // distant wash) and brown (deep, for thunder).
  function noiseBuffer(seconds, kind) {
    const b = ac.createBuffer(1, ac.sampleRate * seconds, ac.sampleRate);
    const d = b.getChannelData(0);
    let b0 = 0, b1 = 0, b2 = 0, last = 0;
    for (let i = 0; i < d.length; i++) {
      const w = Math.random() * 2 - 1;
      if (kind === "brown") { last = (last + 0.02 * w) / 1.02; d[i] = last * 3.5; }
      else if (kind === "pink") { b0 = 0.997 * b0 + 0.029591 * w; b1 = 0.985 * b1 + 0.032534 * w; b2 = 0.95 * b2 + 0.048056 * w; d[i] = (b0 + b1 + b2 + w * 0.05) * 1.6; }
      else d[i] = w;
    }
    return b;
  }
  let white = null, pink = null, browns = [], dropTimer = 0;
  function setupAudio() {
    ac = new AudioContext();
    const comp = ac.createDynamicsCompressor();
    master = ac.createGain(); master.gain.value = 0.8;
    master.connect(comp).connect(ac.destination);
    white = noiseBuffer(2, "white");
    pink = noiseBuffer(6, "pink");
    browns = [noiseBuffer(7, "brown"), noiseBuffer(7, "brown"), noiseBuffer(7, "brown")];
    rainGain = ac.createGain(); rainGain.gain.value = 0;
    rainGain.connect(master);
    // The wash: rain on the whole forest, far away and soft.
    const bed = ac.createBufferSource(); bed.buffer = pink; bed.loop = true;
    const lp = ac.createBiquadFilter(); lp.type = "lowpass"; lp.frequency.value = 1200;
    const hp = ac.createBiquadFilter(); hp.type = "highpass"; hp.frequency.value = 150;
    const bedGain = ac.createGain(); bedGain.gain.value = 0.07;
    bed.connect(hp).connect(lp).connect(bedGain).connect(rainGain);
    bed.start();
    const lfo = ac.createOscillator(); lfo.frequency.value = 0.05;
    const depth = ac.createGain(); depth.gain.value = 0.02;
    lfo.connect(depth).connect(bedGain.gain); lfo.start();
  }

  // Single drops on leaves, a few dozen a second, each a tiny burst of noise
  // at its own pitch, loudness and place left to right; now and then a fat
  // drip from a leaf. Scheduled a little ahead so the timing stays even.
  function drop(t, heavy) {
    const src = ac.createBufferSource(); src.buffer = white;
    const bp = ac.createBiquadFilter(); bp.type = "bandpass";
    bp.frequency.value = heavy ? 500 + Math.random() * 900 : 1800 + Math.random() * 5200;
    bp.Q.value = heavy ? 6 + Math.random() * 6 : 2 + Math.random() * 8;
    const g = ac.createGain();
    const peak = heavy ? 0.5 + Math.random() * 0.4 : 0.05 + Math.random() * 0.22;
    const len = heavy ? 0.05 + Math.random() * 0.06 : 0.008 + Math.random() * 0.03;
    g.gain.setValueAtTime(0.0001, t);
    g.gain.exponentialRampToValueAtTime(peak, t + 0.002);
    g.gain.exponentialRampToValueAtTime(0.0001, t + len);
    const pan = ac.createStereoPanner(); pan.pan.value = Math.random() * 2 - 1;
    src.connect(bp).connect(g).connect(pan).connect(rainGain);
    src.start(t, Math.random() * 1.5); src.stop(t + len + 0.02);
  }
  function scheduleDrops() {
    if (!ac || ac.state !== "running") return;
    const now = ac.currentTime;
    for (let i = 0; i < 9; i++) drop(now + 0.05 + Math.random() * 0.2, false);
    if (Math.random() < 0.18) drop(now + 0.05 + Math.random() * 0.2, true);
  }
  function setSound(v) {
    on = v;
    localStorage.setItem("speakeasy:sound", on ? "on" : "off");
    if (btn) { btn.setAttribute("aria-pressed", String(on)); btn.title = on ? "Turn rain sound off" : "Turn rain sound on"; }
    if (on && !ac) setupAudio();
    if (!ac) return;
    if (on) ac.resume();
    clearInterval(dropTimer);
    if (on) dropTimer = setInterval(scheduleDrops, 200);
    rainGain.gain.cancelScheduledValues(ac.currentTime);
    rainGain.gain.setTargetAtTime(on ? 0.09 : 0, ac.currentTime, 0.6);
    if (!on) setTimeout(() => { if (!on && ac) ac.suspend(); }, 2500);
  }

  const pick = (lo, hi) => lo + Math.random() * (hi - lo);
  const Storm = {
    // A thunderclap after the flash, different every time: a distant
    // rumble, a long roll, a close crack and boom, or a short clap. Further
    // strikes arrive later and sound softer and lower.
    thunder(distance) {
      if (!on || !ac || ac.state !== "running") return;
      const kind = distance < 0.45 ? (Math.random() < 0.6 ? "crack" : "clap") : Math.random() < 0.5 ? "roll" : "rumble";
      const t0 = ac.currentTime + 0.4 + distance * 2.4;
      const loud = (0.95 - distance * 0.55) * pick(0.75, 1.1);
      const dur = { crack: pick(3.5, 6), clap: pick(1.8, 3), roll: pick(6, 9.5), rumble: pick(4, 7) }[kind];
      const swells = { crack: 2, clap: 1, roll: 3 + Math.floor(Math.random() * 4), rumble: 2 + Math.floor(Math.random() * 2) }[kind];
      const top = { crack: pick(700, 1100), clap: pick(500, 900), roll: pick(260, 480), rumble: pick(140, 260) }[kind] * (1 - distance * 0.4);

      const src = ac.createBufferSource(); src.buffer = browns[Math.floor(Math.random() * browns.length)];
      src.playbackRate.value = pick(0.75, 1.25);
      const lp = ac.createBiquadFilter(); lp.type = "lowpass"; lp.Q.value = pick(0.5, 2);
      lp.frequency.setValueAtTime(top, t0);
      lp.frequency.exponentialRampToValueAtTime(Math.max(60, top * 0.18), t0 + dur);
      const g = ac.createGain();
      g.gain.setValueAtTime(0.0001, t0);
      g.gain.exponentialRampToValueAtTime(loud, t0 + (kind === "rumble" || kind === "roll" ? pick(0.3, 0.9) : pick(0.02, 0.08)));
      let t = t0 + 0.4;
      for (let i = 1; i <= swells; i++) {
        t += pick(0.4, (dur - 1) / swells + 0.2);
        g.gain.exponentialRampToValueAtTime(loud * pick(0.25, 0.85) * (kind === "roll" ? 1 : 1 / i), Math.min(t, t0 + dur - 0.5));
      }
      g.gain.exponentialRampToValueAtTime(0.0001, t0 + dur);
      const pan = ac.createStereoPanner(); pan.pan.value = pick(-0.7, 0.7);
      src.connect(lp).connect(g).connect(pan).connect(master);
      src.start(t0, pick(0, 0.8)); src.stop(t0 + dur + 0.1);

      if (kind === "crack" || kind === "clap") { // the sharp tearing sound of a close strike
        const crack = ac.createBufferSource(); crack.buffer = white;
        const hp = ac.createBiquadFilter(); hp.type = "highpass"; hp.frequency.value = pick(1200, 2600);
        const cg = ac.createGain();
        const cl = pick(0.15, 0.45);
        cg.gain.setValueAtTime(0.0001, t0 - 0.04);
        cg.gain.exponentialRampToValueAtTime(pick(0.15, 0.32) * (1 - distance), t0);
        cg.gain.exponentialRampToValueAtTime(0.0001, t0 + cl);
        crack.connect(hp).connect(cg).connect(pan);
        crack.start(t0 - 0.04, Math.random()); crack.stop(t0 + cl + 0.05);
      }
      if (kind === "crack" || (kind === "roll" && Math.random() < 0.5)) { // a deep boom felt more than heard
        const osc = ac.createOscillator(); osc.type = "sine";
        osc.frequency.setValueAtTime(pick(48, 70), t0);
        osc.frequency.exponentialRampToValueAtTime(pick(28, 38), t0 + 2);
        const og = ac.createGain();
        og.gain.setValueAtTime(0.0001, t0);
        og.gain.exponentialRampToValueAtTime(loud * 0.5, t0 + 0.06);
        og.gain.exponentialRampToValueAtTime(0.0001, t0 + pick(1.5, 2.8));
        osc.connect(og).connect(master);
        osc.start(t0); osc.stop(t0 + 3);
      }
    },
    pause() { if (ac && ac.state === "running") ac.suspend(); },
    resume() { if (ac && on) ac.resume(); },
  };

  if (btn) {
    btn.hidden = false;
    // Shown off until sound actually plays: a browser starts it only after
    // the visitor clicks or presses a key on the page.
    btn.setAttribute("aria-pressed", "false");
    // Left on last visit but not yet started: the first click starts it.
    btn.onclick = () => setSound(on && (!ac || ac.state !== "running") ? true : !on);
    // Browsers start sound only after a click or key press on the page.
    if (on) {
      const first = (e) => {
        removeEventListener("pointerdown", first, true); removeEventListener("keydown", first, true);
        if (!btn.contains(e.target)) setSound(true); // a click on the button itself toggles it
      };
      addEventListener("pointerdown", first, true); addEventListener("keydown", first, true);
    }
  }
  // On a small screen the button can end up over the cards while the page
  // scrolls; it fades out there and comes back over the background.
  if (btn) {
    let queued = false;
    const check = () => {
      queued = false;
      const b = btn.getBoundingClientRect();
      const range = document.createRange();
      const over = [...document.querySelectorAll(".panel, .feed, .pool-line, .prover-line, .how summary, .how-grid, .how .warn, .foot > *")].some((el) => {
        if (el.closest("[hidden]")) return false;
        range.selectNodeContents(el); // the content itself, not a full-width box around it
        const r = range.getBoundingClientRect();
        return r.width && r.left < b.right && r.right > b.left && r.top < b.bottom && r.bottom > b.top;
      });
      btn.classList.toggle("over", over);
    };
    const queue = () => { if (!queued) { queued = true; requestAnimationFrame(check); } };
    addEventListener("scroll", queue, { passive: true });
    addEventListener("resize", queue);
    new MutationObserver(queue).observe(document.body, { childList: true, subtree: true, attributes: true, attributeFilter: ["hidden", "open"] });
    queue();
  }
  // Thunder keeps time with the sound on even when the sky does not flash.
  if (still) setInterval(() => Storm.thunder(0.3 + Math.random() * 0.7), EVERY);

  build();
  if (still) frame(performance.now()); else start();
})();
