# Security policy

## Reporting a vulnerability

Please report a vulnerability in mangosim itself privately, not in a public issue.

- **Preferred:** GitHub private vulnerability reporting. Open the repository's **Security** tab and choose **Report a vulnerability**.
- **Otherwise:** write to team@escoza.com.

Include the mangosim release tag or commit, your Go version, OS and architecture, the exact command, and what an attacker gains. A seed and a trace that show the problem help most.

**Response:** a first answer within 7 days, and a fix or a plan within 90 days. We will tell you when a fix ships and credit you in the release notes unless you ask us not to.

## Scope

In scope: the mangosim tool and its libraries in this repository: the `mangosim` command, the simulator host, the `sim` Go API, trace and replay handling, and the example services as shipped.

Out of scope: bugs that mangosim finds in other projects. Report those to the project that has the bug, through its own security policy or issue tracker. A run that shows a bug in your code under test is mangosim working, not a mangosim vulnerability.

mangosim builds the code you give it with your Go toolchain and runs it, and your scenario's host-side code runs natively in the host process. The simulator is a test tool, not a sandbox: do not rely on it to contain code you do not trust.

## Supported versions

mangosim is before 1.0. Only the latest release gets security fixes; please upgrade before you report.

| version | supported |
|---|---|
| latest release | yes |
| anything older | no |
