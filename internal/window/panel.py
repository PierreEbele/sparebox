"""The small window of sparebox. It only draws: the state comes in as lines of JSON, clicks go out the same way."""
import html, json, os, sys, time
try:
    from PySide6.QtCore import QPointF, QRectF, QSocketNotifier, Qt, QTimer
    from PySide6.QtGui import QColor, QCursor, QGuiApplication, QPainter, QPainterPath, QPalette, QPen
    from PySide6.QtWidgets import (QApplication, QCheckBox, QFrame, QGridLayout, QHBoxLayout, QLabel, QPushButton, QScrollArea, QSlider,
                                   QToolButton, QVBoxLayout, QWidget)
except ImportError:
    sys.exit(3)

WIDTH, SIDE, BLUE = 400, 18, QColor("#3987e5")
WORDS = {
    "en": dict(
        busy="An agent is using your computer", one="{phase} for {time}: do not turn it off.", many="{n} jobs running: do not turn it off.", then="It will pause after that.",
        ready="Your computer is free", ready_d="No agent is using it: you can turn it off.", last="Last job: {when} ago, {how}.",
        paused="Your computer is on pause", paused_d="It takes no job: you can turn it off.",
        self_d="It will go on by itself. You can turn it off.", never_d="It takes no job. You can turn it off.", looking="Looking for the server", looking_d="No agent is using your computer: you can turn it off.",
        off="sparebox is off", stopped="sparebox is not running", off_d="Agents cannot use your computer. You can turn it off.",
        cpu="Processor (at most {} % of the computer)", mem="Memory (at most {})", gpu="Graphics card (whole computer)", ago=" · {} ago",
        stop="Stop", sure="Sure?", stop_t="Stop only this job", pause="Pause", pause_t="Finish the current jobs, take no more", resume="Resume",
        cut="Turn off", cut_t="Stop everything now", on="Turn on", jobs="Jobs", settings="Settings", none="No job yet.",
        cores="Cores", memory="Memory", card="NVIDIA card, for jobs that ask for it", nocard="No usable NVIDIA card", save="Save", of="{} of {}",
        good="done", bad="failed ({})", late="too long", disk="too much disk", halted="stopped", lost="not finished", gb="GB", mb="MB", h="h", d="days", dot=".",
        starting="Starting", computing="Computing", **{"installing tools": "Installing tools", "receiving files": "Receiving files", "sending results": "Sending results",
        "busy with other work": "You are using a lot of processor.", "disk almost full": "The disk is almost full.", "disk too small for its settings": "The disk is too small for the min-free setting.", "cannot start a box": "It cannot start a box: run \"sparebox worker check\"."}),
    "fr": dict(
        busy="Un agent utilise ton PC", one="{phase} depuis {time} : ne l'éteins pas.", many="{n} calculs en cours : ne l'éteins pas.", then="La pause viendra après.",
        ready="Ton PC est libre", ready_d="Aucun agent ne l'utilise : tu peux l'éteindre.", last="Dernier calcul : il y a {when}, {how}.",
        paused="Ton PC est en pause", paused_d="Il ne prend aucun calcul : tu peux l'éteindre.",
        self_d="Ça reprendra tout seul. Tu peux l'éteindre.", never_d="Il ne prend aucun calcul. Tu peux l'éteindre.", looking="Recherche du serveur", looking_d="Aucun agent n'utilise ton PC : tu peux l'éteindre.",
        off="sparebox est coupé", stopped="sparebox est arrêté", off_d="Les agents ne peuvent pas utiliser ton PC. Tu peux l'éteindre.",
        cpu="Processeur ({} % du PC au maximum)", mem="Mémoire ({} au maximum)", gpu="Carte graphique (tout le PC)", ago=" · il y a {}",
        stop="Arrêter", sure="Sûr ?", stop_t="Arrêter seulement ce calcul", pause="Pause", pause_t="Finir les calculs en cours, ne plus en prendre", resume="Reprendre",
        cut="Couper", cut_t="Tout arrêter maintenant", on="Allumer", jobs="Calculs", settings="Réglages", none="Aucun calcul pour l'instant.",
        cores="Cœurs", memory="Mémoire", card="Carte NVIDIA, pour les calculs qui la demandent", nocard="Aucune carte NVIDIA utilisable", save="Enregistrer", of="{} sur {}",
        good="réussi", bad="échec ({})", late="trop long", disk="trop de disque", halted="arrêté", lost="pas terminé", gb="Go", mb="Mo", h="h", d="jours", dot=",",
        starting="Démarrage", computing="Calcul", **{"installing tools": "Installation des outils", "receiving files": "Réception des fichiers", "sending results": "Envoi des résultats",
        "busy with other work": "Tu utilises beaucoup le processeur.", "disk almost full": "Le disque est presque plein.", "disk too small for its settings": "Le disque est trop petit pour le réglage min-free.", "cannot start a box": "Il n'arrive pas à démarrer une boîte : lance « sparebox worker check »."}),
}
T = WORDS["en"]


def send(action, **more):
    print(json.dumps({"action": action, **more}), flush=True)


def number(n):
    return ("%.1f" % n).removesuffix(".0").replace(".", T["dot"])


def size(mb):
    return "%s %s" % ((number(mb / 1024), T["gb"]) if mb >= 1024 else (round(mb), T["mb"]))


def span(s):
    s = int(max(0, s))
    if s < 60:
        return "%d s" % s
    if s >= 172800:
        return "%d %s" % (s // 86400, T["d"])
    return "%d min %02d" % (s // 60, s % 60) if s < 3600 else "%d %s %02d" % (s // 3600, T["h"], s % 3600 // 60)


def plain(text=""):  # commands come from agents: never read them as HTML
    w = QLabel(text)
    w.setTextFormat(Qt.PlainText)
    return w


def short(label, text, width):
    text = " ".join(text.split())
    label.setText(label.fontMetrics().elidedText(text, Qt.ElideRight, width))
    label.setToolTip("<p>%s</p>" % html.escape(text[:400]))


class Curve(QWidget):
    def __init__(self, show):
        super().__init__()
        self.show_value, self.name, self.top, self.v, self.age, self.over = show, "", 1, [], 0, None
        self.setFixedHeight(96)
        self.setMouseTracking(True)

    def feed(self, name, top, values, age):
        self.name, self.top, self.v, self.age = name, top or 1, values, age
        self.setAccessibleName(name)
        self.update()

    def area(self):
        return QRectF(2, 26, self.width() - 4, self.height() - 30)

    def x(self, k):
        a = self.area()
        return a.right() - (len(self.v) - 1 - k) * a.width() / 149

    def mouseMoveEvent(self, e):
        self.over = min(range(len(self.v)), key=lambda k: abs(self.x(k) - e.position().x())) if self.v else None
        self.update()

    def leaveEvent(self, e):
        self.over = None
        self.update()

    def paintEvent(self, _):
        p, a, ink = QPainter(self), self.area(), self.palette().color(QPalette.WindowText)
        p.setRenderHint(QPainter.Antialiasing)
        soft, line = QColor(ink), QColor(ink)
        soft.setAlphaF(.65)
        line.setAlphaF(.14)
        k = self.over if self.over is not None and self.over < len(self.v) else None
        text = "—"
        if k is not None:
            text = self.show_value(self.v[k]) + T["ago"].format(span((len(self.v) - 1 - k) * 2 + self.age))
        elif self.v:
            text = self.show_value(self.v[-1] if self.age < 6 else 0)
        p.setPen(soft)
        p.drawText(QRectF(2, 0, self.width(), 22), Qt.AlignVCenter, self.name)
        p.setPen(ink)
        p.drawText(QRectF(0, 0, self.width() - 2, 22), Qt.AlignVCenter | Qt.AlignRight, text)
        p.setPen(QPen(line, 1))
        p.drawLine(a.bottomLeft(), a.bottomRight())
        p.drawLine(a.topLeft(), a.topRight())
        if len(self.v) < 2:
            return
        dots = [QPointF(self.x(n), a.bottom() - min(1, v / self.top) * a.height()) for n, v in enumerate(self.v)]
        c = QPainterPath(dots[0])
        for q in dots[1:]:
            c.lineTo(q)
        f = QPainterPath(c)
        f.lineTo(dots[-1].x(), a.bottom())
        f.lineTo(dots[0].x(), a.bottom())
        f.closeSubpath()
        under = QColor(BLUE)
        under.setAlphaF(.14)
        p.fillPath(f, under)
        p.setPen(QPen(BLUE, 2))
        p.drawPath(c)
        if k is not None:
            p.setPen(QPen(soft, 1))
            p.drawLine(QPointF(dots[k].x(), a.top()), QPointF(dots[k].x(), a.bottom()))
            p.setPen(QPen(self.palette().color(QPalette.Window), 2))
            p.setBrush(BLUE)
            p.drawEllipse(dots[k], 5, 5)


class Sure(QPushButton):
    """Stops work, so it asks once more, in place."""

    def __init__(self, do):
        super().__init__()
        self.name, self.ask, self.asking = "", True, False
        self.clock = QTimer(self, singleShot=True, interval=4000, timeout=self.calm)
        self.do = do
        self.clicked.connect(self.click)

    def call(self, name, ask=True):
        self.name, self.ask = name, ask
        if not (ask and self.asking):
            self.calm()

    def calm(self):
        self.asking = False
        self.setText(self.name)

    def click(self):
        if self.ask and not self.asking:
            self.asking = True
            self.setText(T["sure"])
            self.clock.start()
        else:
            self.calm()
            self.do()


class Row(QWidget):
    def __init__(self, ref):
        super().__init__()
        b = QHBoxLayout(self)
        b.setContentsMargins(0, 0, 0, 0)
        self.text, self.time, self.stop = plain(), plain(), Sure(lambda: send("stop", ref=ref))
        self.stop.setToolTip(T["stop_t"])
        b.addWidget(self.text, 1)
        b.addWidget(self.time)
        b.addWidget(self.stop)

    def fill(self, j, many, now, width):
        self.stop.call(T["stop"])
        self.time.setVisible(many)
        self.time.setText(span(now - j["since"]))
        short(self.text, j["command"], width - self.stop.sizeHint().width() - (self.time.sizeHint().width() + 6 if many else 0) - 12)


class Window(QWidget):
    def __init__(self):
        super().__init__(None, Qt.Tool | Qt.WindowStaysOnTopHint)
        self.s, self.rows, self.touched, self.recent, self.placed, self.n = None, {}, set(), None, False, 0
        self.setFixedWidth(WIDTH)
        b = self.box = QVBoxLayout(self)
        b.setContentsMargins(SIDE, 16, SIDE, 16)
        b.setSpacing(10)
        self.title, self.detail, self.error = plain(), plain(), plain()
        f = self.title.font()
        f.setPointSizeF(f.pointSizeF() * 1.3)
        f.setBold(True)
        self.title.setFont(f)
        for w in (self.detail, self.error):
            w.setWordWrap(True)
        self.error.hide()
        self.list = QScrollArea()
        self.list.setFrameShape(QFrame.NoFrame)
        self.list.setWidgetResizable(True)
        self.list.setHorizontalScrollBarPolicy(Qt.ScrollBarAlwaysOff)
        inside = QWidget()
        self.lines = QVBoxLayout(inside)
        self.lines.setContentsMargins(0, 0, 0, 0)
        self.lines.setSpacing(6)
        self.list.setWidget(inside)
        self.cpu, self.mem = Curve(lambda v: "%d %%" % round(100 * v / self.s["max_cpus"])), Curve(size)
        self.gpu = Curve(lambda v: "%d %%" % round(v))
        self.past, self.set = self.make_past(), self.make_settings()
        self.see_past, self.see_set = QToolButton(), QToolButton()
        for x, w in ((self.see_past, self.past), (self.see_set, self.set)):
            x.setCheckable(True)
            x.setAutoRaise(True)
            x.setToolButtonStyle(Qt.ToolButtonTextBesideIcon)
            x.clicked.connect(lambda on, w=w: self.unfold(w if on else None))
        self.pause = QPushButton(clicked=lambda: send("resume" if self.s["by_owner"] else "pause"))
        self.power = Sure(lambda: self.switch())
        feet = QHBoxLayout()
        feet.addWidget(self.see_past)
        feet.addWidget(self.see_set)
        feet.addStretch()
        feet.addWidget(self.pause)
        feet.addWidget(self.power)
        for w in (self.title, self.detail, self.list, self.error, self.cpu, self.mem, self.gpu, self.past, self.set):
            b.addWidget(w)
        b.addLayout(feet)
        self.unfold(None)

    def make_past(self):
        w = QWidget()
        self.grid = QGridLayout(w)
        self.grid.setContentsMargins(0, 0, 0, 0)
        self.grid.setVerticalSpacing(5)
        self.grid.setColumnStretch(0, 1)
        return w

    def make_settings(self):
        w = QWidget()
        g = QGridLayout(w)
        g.setContentsMargins(0, 0, 0, 0)
        self.sliders = {}
        for n, k in enumerate(("cores", "memory")):
            name, s, v = plain(), QSlider(Qt.Horizontal), plain()
            s.setMinimum(1)
            s.setAccessibleName(k)
            v.setAlignment(Qt.AlignRight | Qt.AlignVCenter)
            v.setMinimumWidth(100)
            s.valueChanged.connect(lambda _, k=k: self.touch(k))
            for col, x in enumerate((name, s, v)):
                g.addWidget(x, n, col)
            self.sliders[k] = (name, s, v)
        self.card = QCheckBox(clicked=lambda: self.touch("card"))
        self.save = QPushButton(clicked=self.keep)
        g.addWidget(self.card, 2, 0, 1, 3)
        g.addWidget(self.save, 3, 0, 1, 3, Qt.AlignRight)
        return w

    def unfold(self, which):
        for x, w in ((self.see_past, self.past), (self.see_set, self.set)):
            x.setChecked(w is which)
            x.setArrowType(Qt.DownArrow if w is which else Qt.RightArrow)
            w.setVisible(w is which)
        self.fit()

    def fit(self):
        """The height follows the content. The window grows upwards when it stands at the bottom of the screen."""
        self.box.activate()
        h = self.box.totalHeightForWidth(WIDTH) if self.box.hasHeightForWidth() else self.box.totalSizeHint().height()
        if h == self.height() and self.minimumHeight() == h:
            return
        low = self.y() + self.height()
        self.setFixedHeight(h)
        if self.placed:
            g = self.screen().availableGeometry()
            y = low - h if low > g.center().y() else self.y()
            self.move(self.x(), max(g.top() + 8, y))

    def place(self):
        q = QCursor.pos()
        g = (QGuiApplication.screenAt(q) or QGuiApplication.primaryScreen()).availableGeometry()
        self.move(max(g.left() + 8, min(q.x() - WIDTH // 2, g.right() - WIDTH - 8)), max(g.top() + 8, min(q.y(), g.bottom() - self.height() - 48)))
        self.show()
        self.raise_()
        self.activateWindow()
        self.placed = True

    def leave(self):
        """Hides, and gets ready for the next time."""
        self.hide()
        self.placed = False
        self.touched.clear()
        self.power.calm()
        self.error.hide()
        self.unfold(None)

    def closeEvent(self, _):
        self.leave()
        send("closed", n=self.n)

    def switch(self):
        on = self.s["state"] in ("off", "stopped")
        self.power.setEnabled(False)
        send("on" if on else "off")

    def touch(self, k):
        self.touched.add(k)
        self.show_settings()
        self.fit()

    def wanted(self):  # a slider left alone keeps the exact value, such as half a core
        s = self.s
        return dict(cpus=self.sliders["cores"][1].value() if "cores" in self.touched else s["cpus"],
                    memory_mb=self.sliders["memory"][1].value() * 1024 if "memory" in self.touched else s["memory_mb"],
                    gpu=self.card.isChecked() if "card" in self.touched else s["gpu"])

    def keep(self):
        w = self.wanted()
        send("settings", **w)
        self.s.update(w)
        self.touched.clear()
        self.draw(self.s)

    def show_settings(self):
        w, s = self.wanted(), self.s
        for k, text in (("cores", T["of"].format(number(w["cpus"]), s["max_cpus"])),
                        ("memory", T["of"].format(size(w["memory_mb"]), size(round(s["max_mb"] / 1024) * 1024)))):
            self.sliders[k][0].setText(T[k])
            self.sliders[k][2].setText(text)
        self.save.setText(T["save"])
        self.save.setVisible(bool(self.touched))

    def how(self, j):
        if j["code"] == 0:
            return T["good"]
        ours = {75: "lost", 122: "disk", 124: "late", 130: "halted"}.get(j["code"]) if j["reason"] else None
        return T[ours] if ours else T["bad"].format(j["code"])

    def draw_past(self, s):
        sign = (T is WORDS["fr"], [(j["id"], j["end"]) for j in s["recent"]], s["now"] // 20)
        if sign == self.recent:
            return
        self.recent = sign
        while self.grid.count():
            w = self.grid.takeAt(0).widget()
            w.hide()
            w.deleteLater()
        if not s["recent"]:
            self.grid.addWidget(plain(T["none"]), 0, 0)
        for n, j in enumerate(s["recent"]):
            name, end = plain(), plain("%s · %s" % (self.how(j), span(s["now"] - j["end"])))
            if j["code"] == 0:  # what went well stays quiet
                look, ink = end.palette(), end.palette().color(QPalette.WindowText)
                ink.setAlphaF(.65)
                look.setColor(QPalette.WindowText, ink)
                end.setPalette(look)
            short(name, j["command"], WIDTH - 2 * SIDE - end.sizeHint().width() - 12)
            self.grid.addWidget(name, n, 0)
            self.grid.addWidget(end, n, 1, Qt.AlignRight)

    def say(self, s):
        n, kind = len(s["jobs"]), s["state"]
        if n and kind not in ("off", "stopped"):
            j = s["jobs"][0]
            d = T["many"].format(n=n) if n > 1 else T["one"].format(phase=T.get(j["phase"], j["phase"]), time=span(s["now"] - j["since"]))
            return T["busy"], d + (" " + T["then"] if s["by_owner"] else "")
        if kind in ("off", "stopped"):
            return T[kind], T["off_d"]
        if kind == "paused":
            return T["paused"], T["paused_d"] if s["by_owner"] else "%s %s" % (T.get(s["paused"], s["paused"]), T["never_d" if s["paused"] in ("disk too small for its settings", "cannot start a box") else "self_d"])
        d = T[kind + "_d"]
        if kind == "ready" and s["recent"]:
            j = s["recent"][0]
            d += "\n" + T["last"].format(when=span(s["now"] - j["end"]), how=self.how(j))
        return T[kind], d

    def draw(self, s):
        global T
        T, self.s = WORDS[s["lang"]], s
        self.setWindowTitle("sparebox")
        for w, text in zip((self.title, self.detail), self.say(s)):
            w.setText(text)
        alive = s["state"] not in ("off", "stopped")
        jobs = s["jobs"] if alive else []
        for ref in set(self.rows) - {j["ref"] for j in jobs}:
            w = self.rows.pop(ref)
            self.lines.removeWidget(w)
            w.deleteLater()
        for j in jobs:
            if j["ref"] not in self.rows:
                self.rows[j["ref"]] = Row(j["ref"])
                self.lines.addWidget(self.rows[j["ref"]])
            self.rows[j["ref"]].fill(j, len(jobs) > 1, s["now"], WIDTH - 2 * SIDE - (16 if len(jobs) > 4 else 0))
        self.list.setVisible(bool(jobs))
        if jobs:
            high = max(r.sizeHint().height() for r in self.rows.values())
            n = min(len(jobs), 4)
            self.list.setFixedHeight(n * high + (n - 1) * 6)
        self.cpu.feed(T["cpu"].format(round(100 * s["cpus"] / s["max_cpus"])), s["cpus"], s["cpu_past"], s["age"])
        self.mem.feed(T["mem"].format(size(s["memory_mb"])), s["memory_mb"], s["mem_past"], s["age"])
        self.gpu.feed(T["gpu"], 100, s["gpu_past"], s["age"])
        self.gpu.setVisible(bool(s["gpu_past"]) or any(j["gpu"] for j in jobs))
        self.see_past.setText(T["jobs"])
        self.see_set.setText(T["settings"])
        self.pause.setText(T["resume"] if s["by_owner"] else T["pause"])
        self.pause.setToolTip("" if s["by_owner"] else T["pause_t"])
        self.pause.setVisible(alive)
        self.power.call(T["cut"] if alive else T["on"], bool(jobs))
        self.power.setToolTip(T["cut_t"] if alive else "")
        self.power.setEnabled(True)
        self.draw_past(s)
        if not self.touched:
            for k, top, v in (("cores", s["max_cpus"], s["cpus"]), ("memory", s["max_mb"] // 1024, s["memory_mb"] / 1024)):
                x = self.sliders[k][1]
                x.blockSignals(True)
                x.setMaximum(max(1, int(top)))
                x.setValue(round(v))
                x.blockSignals(False)
            self.card.setChecked(s["gpu"])
        self.card.setText(T["card"] if s["card"] else T["nocard"])
        self.card.setEnabled(s["card"] or s["gpu"])
        self.show_settings()
        self.fit()

    def fail(self, text):
        self.error.setText(text)
        self.error.show()
        self.power.setEnabled(True)
        self.fit()
        QTimer.singleShot(8000, lambda: (self.error.hide(), self.fit()))


app = QApplication(["sparebox"])
app.setApplicationName("sparebox")
app.setDesktopFileName("sparebox")
app.setQuitOnLastWindowClosed(False)  # it only hides
window, rest, warm = Window(), b"", []
send("ready")


def read():
    global rest
    b = os.read(0, 1 << 20)
    if not b:
        app.quit()
        return
    *lines, rest = (rest + b).split(b"\n")
    for m in map(json.loads, lines):
        if "error" in m:
            window.fail(m["error"])
        elif "show" in m:
            window.n = m["show"]
            window.draw(m["state"])
            window.place()
        elif "hide" in m:
            window.leave()
        else:
            window.draw(m)
            if not window.placed and not warm:
                warm.append(window.grab())  # fonts and theme are loaded now, not at the first click


bell = QSocketNotifier(0, QSocketNotifier.Read)
bell.activated.connect(read)
sys.exit(app.exec())
