package codemap_test

import "testing"

// A call through super reaches the method in the nearest class the
// caller's class comes from that defines it: never the caller's own, a
// sibling's, or an unrelated class's; with two bases defining it, a maybe.
func TestSuperCalls(t *testing.T) {
	db, key := mapOf(t, map[string]string{
		"base.py":       "class Base:\n    def run(self):\n        pass\n\n    def __init__(self):\n        pass\n",
		"mid.py":        "from base import Base\n\n\nclass Mid(Base):\n    pass\n",
		"leaf.py":       "from mid import Mid\n\n\nclass Leaf(Mid):\n    def run(self):\n        super().run()\n\n    def __init__(self):\n        super().__init__()\n",
		"sib.py":        "from base import Base\n\n\nclass Sib(Base):\n    def run(self):\n        return 1\n",
		"decoy.py":      "class Mid:\n    def run(self):\n        pass\n",
		"other.py":      "class Other:\n    def run(self):\n        pass\n",
		"two.py":        "from base import Base\nfrom other import Other\n\n\nclass Two(Base, Other):\n    def go(self):\n        super().run()\n",
		"skip.py":       "class A:\n    def m(self):\n        pass\n\n\nclass B(A):\n    def m(self):\n        pass\n\n\nclass C(B):\n    def m(self):\n        super(B, self).m()\n",
		"err.py":        "class Failed(Exception):\n    def __init__(self):\n        super().__init__()\n",
		"web/shape.ts":  "export class Shape {\n  draw() {}\n}\n",
		"web/circle.ts": "import { Shape } from './shape';\nexport class Circle extends Shape {\n  draw() {\n    super.draw();\n  }\n}\n",
		"web/square.ts": "import { Shape } from './shape';\nexport class Square extends Shape {\n  draw() {}\n}\n",
		"mixed.py":      "from somelib import Mixin\nfrom base import Base\n\n\nclass Mixed(Mixin, Base):\n    def go(self):\n        super().run()\n",
		"after.py":      "from somelib import Mixin\nfrom base import Base\n\n\nclass After(Base, Mixin):\n    def go(self):\n        super().run()\n",
		"web/other.ts":  "export class Other {\n  draw() {}\n}\n",
		"web/anon.ts":   "import { Shape } from './shape';\nimport { Other } from './other';\nexport class Anon extends Shape {\n  f() {\n    return class extends Other {};\n  }\n  draw() {\n    super.draw();\n  }\n}\n",
	})
	check := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s:\ngot:\n%s\nwant:\n%s", what, got, want)
		}
	}
	check("the base two classes up; after a library's base, a maybe", callers(t, db, key, one(t, db, key, "Base.run", "base.py")), `after.py:7 in After.go (worked out)
leaf.py:6 in Leaf.run (worked out)
mixed.py:7 in Mixed.go (unclear)
two.py:7 in Two.go (unclear)`)
	check("the caller's own class", callers(t, db, key, one(t, db, key, "Leaf.run", "leaf.py")), ``)
	check("a class named like a base", callers(t, db, key, one(t, db, key, "Mid.run", "decoy.py")), ``)
	check("a sibling class", callers(t, db, key, one(t, db, key, "Sib.run", "sib.py")), ``)
	check("the other of two bases", callers(t, db, key, one(t, db, key, "Other.run", "other.py")), `two.py:7 in Two.go (unclear)`)
	check("a library's base", callers(t, db, key, one(t, db, key, "Base.__init__", "base.py")), `leaf.py:9 in Leaf.__init__ (worked out)`)
	check("super(B, self) looks after B", callers(t, db, key, one(t, db, key, "A.m", "skip.py")), `skip.py:13 in C.m (worked out)`)
	check("so not at B", callers(t, db, key, one(t, db, key, "B.m", "skip.py")), ``)
	check("JavaScript's super", callers(t, db, key, one(t, db, key, "Shape.draw", "web/shape.ts")), `web/anon.ts:8 in Anon.draw (worked out)
web/circle.ts:4 in Circle.draw (worked out)`)
	check("a class written in a method isn't a base", callers(t, db, key, one(t, db, key, "Other.draw", "web/other.ts")), ``)
	check("JavaScript's sibling", callers(t, db, key, one(t, db, key, "Square.draw", "web/square.ts")), ``)
	check("calls", calls(t, db, key, one(t, db, key, "Circle.draw", "web/circle.ts")), `Shape.draw web/shape.ts (worked out)`)
}
