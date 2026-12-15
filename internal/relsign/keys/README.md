# The key panel's releases are signed with

`release.pub` here is the public half of the key that signs `latest.json`
(1.174.0; design/appliances.md, decision 321): the 32 bytes, in base64,
built into every program by `go:embed`. It is written on the build machine
by `node scripts/release-key.mjs new` (or `restore`, from the key kept in
`~/.config/panel/release-signing.pem`).

It is not in the tarballs the tree is passed around in (1.174.1), so that
unpacking a new one over a tree never empties it: without it, a panel is
built with no key and looks for no new version by itself.
