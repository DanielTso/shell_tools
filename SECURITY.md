# Security

Please report a security problem privately, with **Report a vulnerability** on the
[Security tab](https://github.com/DanielTso/shell_tools/security), and not in a public issue.

Only the latest release gets fixes.

These would count, for example:

- stopping a program other than the one shown
- losing or damaging PATH, or changing any other value next to it
- a folder that makes `repohop` start a program just by being listed
- a folder that makes `repohop`, or the git it runs, open a network path, contact a server or send a
  login while it lists repos
- a fetch in `repohop` that starts a program the repo chose, or sends a login somewhere the repo's own
  settings chose
- a folder that makes `lockhound` follow a link out of it, or open a network path

Known limit: if another account or a sync program changes a repo while `repohop` is reading it,
`repohop` notices afterwards and shows the repo as not checked, but a contact may already have
happened. No program can be started that way.
