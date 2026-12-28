# HAProxy patches

Janus's own changes to the HAProxy source, as `git format-patch` files
named `NNNN-short-description.patch`, one directory per branch
(`variants.mk`): the same fix is rebased on each branch's code.
`../Dockerfile` applies a branch's patches in order, on both
architectures (`patch -p1 --forward --fuzz=0`), right after the checked
tarball is copied in: a patch that no longer applies exactly - or that a
release already carries - fails the build. That is the cue to drop it
(or rebase it), not to loosen the check.

Each patch is meant for upstream, in the form it is sent - or is
upstream's own fix, carried until a release has it: its message says
what it fixes and how. Drop it once every pinned branch (`versions.mk`)
carries the fix. HAProxy's version string is left as upstream's.

None at the moment: every pinned branch is HAProxy's own release. The
last one, `BUG/MEDIUM: peers: don't push updates before a reloaded process
resyncs` ([haproxy/haproxy#3613](https://github.com/haproxy/haproxy/issues/3613),
Janus's #701: a reload could reset a stick table's counts on every member
of a cluster), is in HAProxy 3.4.10, 3.2.29 and 3.0.33;
`TestReloadPushesNothingBeforeItsLesson` still checks it on the binary
built. A new patch goes in `<branch>/`, with a line here: the patch, its
branches, what it fixes, where it stands upstream.
