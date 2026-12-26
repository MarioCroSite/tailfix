"""Draws the README pictures: pip install fonttools && python art/src/draw.py"""
from sketch import BAD, FOX, GOOD, INK, MUTED, NOTE, PLAIN, WORLD, YOU, Drawing


def story():
    d = Drawing("story", 330, "An app throws an error, tailfix finds the bug, you review the fix")
    for i, x in enumerate((16, 344, 672)):
        d.rect(x, 16, 312, 298)
        d.badge(x + 24, 40, i + 1)
    d.server(132, 160, 1.15, YOU)
    d.bubble(226, 84, 118, 40, "ERROR!", BAD, 23, (-26, 20))
    d.text(172, 254, "Your app throws an error.\nIt lands in the logs.", 21)
    d.fox(436, 126, 1.05, "think")
    d.page(574, 128, 1.45, PLAIN)
    d.lens(566, 128, 1.2, FOX[0])
    d.text(500, 254, "tailfix finds the bug\nand writes a small fix.", 21)
    d.person(752, 134, 1.25)
    d.page(882, 122, 1.45, GOOD, 3)
    d.check(884, 146, 1)
    d.text(882, 192, "draft PR", 18, GOOD[0])
    d.text(828, 254, "You review it.\nYou decide.", 21)
    d.save()


def error_in_logs():
    d = Drawing("error-in-logs", 400, "Log view of payment-api: mostly normal lines, then a burst of NullPointerException errors")
    d.rect(16, 16, 968, 368)
    d.text(40, 50, "Grafana", 24, WORLD[0], "start")
    d.rect(140, 28, 330, 32, r=6)
    d.text(154, 50, 'logs of  payment-api', 18, MUTED, "start")
    x = 44
    for i, v in enumerate((3, 2, 4, 3, 2, 3, 4, 2, 3, 2, 4, 3, 2, 3, 4, 3, 2, 3, 3, 2, 3, 2)):
        h, e = v * 9, {15: 22, 16: 40, 17: 54, 18: 34}.get(i, 0)
        d.rect(x, 172 - h, 28, h, GOOD, r=2, width=1.5)
        if e:
            d.rect(x, 172 - h - e, 28, e, BAD, True, r=2, width=1.5)
        x += 41.5
    d.line([(36, 174), (962, 174)])
    d.text(600, 104, "something broke", 21, BAD[0], "end")
    d.arrow((608, 98), (654, 110), color=BAD[0])

    def row(y, h, t, kind, style, *lines):
        d.rect(36, y, 926, h, (style[0], style[1] if style is BAD else "#ffffff"), r=5, width=1.5)
        d.text(50, y + 23, t, 18, MUTED, "start")
        d.text(126, y + 23, kind, 18, style[0], "start")
        for i, s in enumerate(lines):
            d.text(196 + (28 if i else 0), y + 23 + i * 23, s, 18, anchor="start")
    row(192, 33, "14:02:07", "info", GOOD, "POST /payments 201")
    row(232, 58, "14:02:09", "ERROR", BAD, "NullPointerException: user is null", "at UserService.getUser (UserService.java:42)")
    row(297, 33, "14:02:14", "ERROR", BAD, "NullPointerException: user is null")
    row(337, 33, "14:02:15", "ERROR", BAD, "NullPointerException: user is null")
    d.save()


def steps():
    d = Drawing("steps", 300, "Five steps: read the logs, hide secrets, group the same error, ask Claude, open a draft PR")
    names = (("Read", "every new line\nin Loki"), ("Hide", "passwords, tokens\nand keys"), ("Group", "12 copies are\none problem"),
             ("Ask Claude", "for the cause\nand a small fix"), ("Check", "the fix, then open\na draft PR"))
    for i, (title, sub) in enumerate(names):
        x = 18 + i * 196
        style = WORLD if i == 3 else GOOD if i == 4 else FOX
        d.rect(x, 24, 172, 252, style)
        cx = x + 86
        d.text(cx, 178, title, 26)
        d.text(cx, 214, sub, 19, MUTED)
        if i < 4:
            d.arrow((x + 174, 96), (x + 193, 96))
        if i == 0:
            d.page(cx - 6, 88, 1.25); d.lens(cx + 12, 94, 1, FOX[0])
        elif i == 1:
            d.shield(cx, 88, 1.5, NOTE)
        elif i == 2:
            for k in range(3):
                d.rect(cx - 40 + k * 9, 58 + k * 11, 62, 36, BAD, k == 2, r=5)
            d.text(cx + 9, 105, "x12", 20, BAD[0])
        elif i == 3:
            d.circle(cx, 88, 34, (WORLD[0], "#ffffff")); d.spark(cx, 88, 1.25)
        else:
            d.page(cx, 88, 1.3, (GOOD[0], "#ffffff"), 2); d.check(cx, 104, 1.1)
    d.save()


def draft_pr():
    d = Drawing("draft-pull-request", 392, "A draft pull request with the cause, a small change to UserService.java and green checks")
    d.rect(16, 16, 700, 360)
    d.tag(36, 34, "Draft", (PLAIN[0], "#e6e8eb"))
    d.text(122, 58, "[PAY-3f9a1c] fix: handle missing user", 25, anchor="start")
    d.text(38, 100, "Why it broke:  getUser() uses a user that was not found.", 20, anchor="start")
    d.text(38, 128, "The fix:  answer \"not found\" instead of crashing.", 20, anchor="start")
    d.rect(36, 148, 660, 148, r=6)
    d.text(52, 174, "UserService.java", 19, MUTED, "start")
    for i, (sign, s, st) in enumerate(((" ", "User user = repository.findById(id);", None), ("-", "return user.toDto();", BAD),
                                      ("+", "if (user == null) throw new UserNotFoundException(id);", GOOD), ("+", "return user.toDto();", GOOD))):
        y = 184 + i * 27
        if st:
            d.out.append(f'<rect x="42" y="{y}" width="648" height="26" fill="{st[1]}"/>')
            d.text(56, y + 19, sign, 20, st[0], "start")
        d.text(78, y + 19, s, 19, anchor="start")
    d.check(52, 326, 1); d.text(72, 333, "build", 20, anchor="start")
    d.check(152, 326, 1); d.text(172, 333, "tests", 20, anchor="start")
    d.tag(604, 312, "tailfix", FOX)
    d.person(852, 96, 1.35)
    d.text(852, 196, "Your turn", 26, YOU[0])
    d.text(852, 228, "Read it, change it,\nmerge it or close it.", 20)
    d.arrow((770, 110), (728, 110), color=YOU[0])
    d.text(852, 308, "tailfix never merges.", 20, MUTED)
    d.save()


def decision():
    d = Drawing("decision", 430, "Bug in the code: draft pull request. Cause elsewhere: issue, no pull request. Already handled: nothing")
    d.fox(98, 190, 1.45, "think")
    d.text(98, 324, "Can I fix this\nin the code?", 23)
    d.line([(196, 205), (222, 205)])
    rows = ((76, GOOD, "Yes, the bug is in the code", "a missing null check, a wrong index", "Draft pull request", "with the fix"),
            (205, NOTE, "No, the cause is somewhere else", "database down, disk full, wrong password", "Issue, no pull request", "with the cause and what to do"),
            (334, PLAIN, "Somebody is already on it", "an open PR or issue, or you said: ignore", "Nothing", "no duplicates, no cost"))
    for y, st, q, ex, res, sub in rows:
        d.arrow((222, 205), (222, y), (262, y), color=st[0], width=2.4) if y != 205 else d.arrow((222, y), (262, y), color=st[0], width=2.4)
        d.text(280, y - 6, q, 24, st[0], "start")
        d.text(280, y + 22, ex, 19, MUTED, "start")
        d.arrow((620, y), (664, y), color=st[0], width=2.4)
        d.rect(680, y - 46, 300, 92, (st[0], "#eef0f2") if st is PLAIN else st, st is not PLAIN)
        if st is GOOD:
            d.page(722, y, 1, (st[0], "#ffffff"), 2); d.check(722, y + 12, .8)
        elif st is NOTE:
            d.circle(722, y, 22, (st[0], "#ffffff")); d.line([(722, y - 11), (722, y + 3)], st[0], 3.4); d.dot(722, y + 11, 2.6, st[0])
        else:
            d.circle(722, y, 22, (st[0], "#ffffff")); d.line([(711, y), (733, y)], st[0], 3.4)
        d.text(866, y - 4, res, 23)
        d.text(866, y + 24, sub, 17, MUTED)
    d.save()


def issue():
    d = Drawing("issue", 306, "The database is down, so tailfix opens an issue with the cause and a suggested action")
    d.database(118, 116, 1.6, BAD)
    d.cross(172, 66, 1.3)
    d.text(118, 214, "The database\nis down.", 22)
    d.arrow((204, 130), (268, 130))
    d.rect(286, 20, 698, 266, (NOTE[0], "#ffffff"))
    d.text(308, 60, "[PAY-b71e04] Not a code fix: Connection refused", 25, anchor="start")
    d.tag(308, 76, "Open", GOOD); d.tag(384, 76, "tailfix", FOX)
    d.text(308, 146, "Root cause:", 21, NOTE[0], "start"); d.text(420, 146, "the database does not accept connections.", 21, anchor="start")
    d.text(308, 184, "Suggested action:", 21, NOTE[0], "start"); d.text(468, 184, "check that it runs and is reachable.", 21, anchor="start")
    d.text(308, 222, "Sample events:", 21, NOTE[0], "start")
    d.rect(308, 234, 652, 36, (MUTED, "#f3f4f1"), r=5, width=1.4)
    d.text(322, 258, "ERROR Connection to db.internal:5432 refused", 18, anchor="start")
    d.save()


def ci_loop():
    d = Drawing("ci-loop", 392, "CI green: done. tailfix broke it: up to three follow-up fixes. Not its fault: one re-run, then a comment. You step in: tailfix stops")
    d.fox(96, 160, 1.35)
    d.text(96, 284, "tailfix watches\nyour CI", 23)
    d.line([(188, 196), (216, 196)])
    rows = ((58, GOOD, "All green", "Done. The PR waits for your review."),
            (150, BAD, "tailfix broke it", "It reads the CI log and pushes another fix, at most 3 times."),
            (242, NOTE, "Something else broke it", "It runs the failed jobs again, once. Then it leaves a comment."),
            (334, YOU, "You step in", "It stops. The PR is yours from then on."))
    for y, st, name, what in rows:
        d.arrow((216, 196), (216, y), (254, y), color=st[0], width=2.4)
        d.rect(268, y - 30, 226, 60, st, True)
        d.text(381, y + 8, name, 22)
        d.arrow((502, y), (534, y), color=st[0])
        d.text(550, y + 7, what, 18.5, anchor="start")
    d.save()


def safety():
    d = Drawing("safety", 318, "Four gates between Claude and your repository: only source files, tests untouched, the fix must fit, always a draft")
    d.circle(74, 124, 42, WORLD, True); d.spark(74, 124, 1.5); d.text(74, 200, "Claude\nsuggests", 21)
    gates = (("Only code", "no config, no CI,\nno dependencies"), ("Tests stay", "existing tests are\nnever changed"),
             ("It must fit", "a fix that does not\napply is rejected"), ("Always a draft", "a human reviews\nand merges"))
    for i, (name, sub) in enumerate(gates):
        x = 150 + i * 178
        d.arrow((x - 28, 124), (x - 4, 124))
        d.rect(x, 28, 146, 208, NOTE)
        d.shield(x + 73, 76, 1.3)
        d.text(x + 73, 142, name, 23)
        d.text(x + 73, 176, sub, 17.5, MUTED)
        d.arrow((x + 73, 238), (x + 73, 262), color=BAD[0]) if i < 3 else None
    d.text(400, 290, "anything else is thrown away", 20, BAD[0])
    d.arrow((832, 124), (860, 124))
    d.page(918, 116, 1.6, GOOD, 3); d.text(918, 200, "Your\nrepository", 21)
    d.save()


def whole_picture():
    d = Drawing("whole-picture", 470, "Apps log to Loki. tailfix reads Loki, asks Claude, opens PRs and issues on GitHub and remembers its place in PostgreSQL")
    d.rect(20, 28, 200, 116, YOU); d.server(68, 90, .85, YOU); d.text(158, 82, "Your\napps", 23)
    d.arrow((224, 86), (322, 86)); d.text(272, 74, "logs", 19, MUTED)
    d.rect(328, 28, 220, 116, WORLD); d.database(378, 88, 1.05); d.text(474, 82, "Loki\nkeeps logs", 22)
    d.arrow((760, 86), (554, 86)); d.text(656, 74, "you look here", 19, MUTED)
    d.rect(766, 28, 214, 116, WORLD)
    for i, h in enumerate((22, 40, 30, 52)):
        d.rect(790 + i * 15, 112 - h, 11, h, (WORLD[0], "#ffffff"), r=1, width=1.6)
    d.text(910, 94, "Grafana", 23)
    d.arrow((438, 148), (438, 192)); d.text(452, 176, "tailfix reads the same logs", 19, MUTED, "start")
    d.rect(20, 198, 960, 124, FOX, width=2.6)
    d.fox(82, 246, .92)
    d.text(170, 236, "tailfix", 30, anchor="start")
    x = 170
    for s in ("hides secrets", "groups errors", "finds the code", "checks the fix", "limits the cost", "watches CI"):
        x = d.tag(x, 262, s, (FOX[0], "#ffffff"), 17) + 9
    for x, w, name, sub in ((20, 290, "Claude", "finds the cause,\nwrites the fix"), (355, 290, "GitHub", "code, draft PRs,\nissues, CI"), (690, 290, "PostgreSQL", "remembers what\nit already read")):
        d.arrow((x + w / 2, 326), (x + w / 2, 360))
        d.rect(x, 366, w, 86, WORLD)
        d.text(x + 186, 396, name, 23)
        d.text(x + 186, 420, sub, 17, MUTED)
        if name == "Claude":
            d.spark(x + 54, 409, 1.4)
        elif name == "GitHub":
            for a, b in (((54, 390), (54, 428)), ((54, 416), (80, 398))):
                d.line([(x + a[0], a[1]), (x + b[0], b[1])], WORLD[0], 2.4)
            for a, b in ((54, 388), (54, 430), (82, 396)):
                d.circle(x + a, b, 6, (WORLD[0], "#ffffff"))
        else:
            d.database(x + 56, 408, .95)
    d.save()


for draw in (story, error_in_logs, steps, draft_pr, decision, issue, ci_loop, safety, whole_picture):
    draw()
