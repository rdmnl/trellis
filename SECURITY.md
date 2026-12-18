# Security policy

## Supported versions

Security fixes go into the latest release of each module: `scaffold` and
`archtest` (see the [releases](https://github.com/rdmnl/trellis/releases)).
Older releases are not patched; upgrade with `go tool scaffold sync`.

## Reporting a vulnerability

Please do not open a public issue. Report it privately with GitHub's
[private vulnerability reporting](https://github.com/rdmnl/trellis/security/advisories/new)
(the repository's **Security** tab, then **Report a vulnerability**).

Say what is affected (the generator, the code it generates, or an archtest
check), the version, and how to reproduce it. You will get an answer as soon
as the maintainer can give one; a fix ships as a new release, and the
advisory credits you if you want.
