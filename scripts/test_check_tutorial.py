import unittest

from check_tutorial import MARKER, parse, rewrite


DOC = f"""# t

```text
$ not checked
out
```

{MARKER}
```text
$ echo a
a
$ printf 'b\\\\nc' \\
  | cat
b
c
$ server -addr 127.0.0.1:1 &
```
""".split("\n")


class ParseTest(unittest.TestCase):
    def test_only_marked_blocks_are_steps(self):
        blocks = parse(DOC)
        self.assertEqual(len(blocks), 1)
        cmds = [s.command for s in blocks[0].steps]
        self.assertEqual(cmds, ["echo a", "printf 'b\\\\nc' \n  | cat", "server -addr 127.0.0.1:1 &"])
        self.assertEqual(blocks[0].steps[1].expected, ["b", "c"])

    def test_rewrite_keeps_commands_and_replaces_outputs(self):
        blocks = parse(DOC)
        out = rewrite(DOC, blocks, [[["A"], ["B"], []]])
        self.assertEqual(parse(out)[0].steps[0].expected, ["A"])
        self.assertEqual(parse(out)[0].steps[1].command, blocks[0].steps[1].command)
        self.assertIn("$ not checked", out)
        self.assertIn("out", out)


if __name__ == "__main__":
    unittest.main()
