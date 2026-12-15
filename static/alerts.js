// Weather station alert banner: polls /api/alerts (wxwatch.go) and shows
// active alerts above the device stats, plus the latest resolved one.
(function () {
    const base = window.location.pathname.includes('/snmp') ? '/snmp' : '';
    const box = document.getElementById('wxAlerts');
    if (!box) return;

    const baseTitle = document.title;
    let lastKey = '';

    function clock(iso) {
        const d = new Date(iso);
        const sameDay = d.toDateString() === new Date().toDateString();
        const time = d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', hour12: false });
        return sameDay ? time : d.toLocaleDateString([], { month: 'short', day: 'numeric' }) + ' ' + time;
    }

    function duration(fromIso, toMs) {
        const min = Math.max(0, Math.round((toMs - new Date(fromIso).getTime()) / 60000));
        if (min < 60) return min + ' min';
        const h = Math.floor(min / 60);
        if (h < 48) return h + 'h ' + String(min % 60).padStart(2, '0') + 'm';
        return Math.floor(h / 24) + ' days';
    }

    function el(tag, cls, text) {
        const e = document.createElement(tag);
        if (cls) e.className = cls;
        if (text != null) e.textContent = text;
        return e;
    }

    function render(data) {
        const active = data.active || [];
        const recent = (data.recent || [])[0];
        const now = Date.now();

        // Skip DOM work when nothing visible changed (minute resolution)
        const key = JSON.stringify([active, recent, Math.floor(now / 60000)]);
        if (key === lastKey) return;
        lastKey = key;

        box.replaceChildren();
        active.forEach(a => {
            const row = el('div', 'wx-alert ' + (a.severity === 'critical' ? 'critical' : 'warning'));
            row.appendChild(el('span', 'wx-alert-icon', a.severity === 'critical' ? '⛔' : '⚠️'));
            const body = el('div', 'wx-alert-body');
            body.appendChild(el('div', 'wx-alert-title', 'Weather station: ' + a.title));
            body.appendChild(el('div', 'wx-alert-detail', a.detail));
            row.appendChild(body);
            const since = el('span', 'wx-alert-since', 'since ' + clock(a.since) + ' · ' + duration(a.since, now));
            row.appendChild(since);
            box.appendChild(row);
        });

        if (recent && !active.length) {
            box.appendChild(el('div', 'wx-alert-recent',
                '✓ Weather station: ' + recent.title + ' — resolved ' + clock(recent.resolved_at) +
                ' after ' + duration(recent.since, new Date(recent.resolved_at).getTime())));
        }

        box.hidden = !box.childElementCount;
        document.title = active.length ? '⚠ (' + active.length + ') ' + baseTitle : baseTitle;
    }

    function load() {
        fetch(base + '/api/alerts', { cache: 'no-store' })
            .then(r => (r.ok ? r.json() : null))
            .then(data => { if (data) render(data); })
            .catch(() => {});
    }

    load();
    setInterval(load, 30000);
})();
