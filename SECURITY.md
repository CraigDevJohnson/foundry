# Security policy

## Reporting a vulnerability

Email [security@craigdevjohnson.com](mailto:security@craigdevjohnson.com) to report
a suspected vulnerability privately. Keep sensitive details out of public issues
and pull requests.

Include the affected revision, potential impact, and reproduction steps or a
minimal proof of concept. Do not include live credentials or personal data.

Security fixes target the current `main` branch. No release support policy has
been established yet.

## If a secret reaches GitHub

1. Treat it as public. Revoke or rotate it with the issuer immediately.
   Update the services that use it and verify the old value no longer works.
2. Notify Craig privately with the commit and file path. Keep the value out
   of messages and logs. Check the issuer's audit logs for unexpected use.
3. Remove the secret from the current files. Coordinate any necessary
   [history cleanup](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/removing-sensitive-data-from-a-repository)
   with Craig, including affected clones, forks and cached copies. A revert
   leaves the original commit readable.
4. Run `task secrets` again and review the full-history Secret scan.
   Resolve the alert only after confirming revocation.

## AWS role identifiers

Deploy and Host control name the roles and the
[AWS account ID](https://docs.aws.amazon.com/accounts/latest/reference/manage-acct-identifiers.html)
already in the OpenTofu configuration. These identifiers let reviewers
check the target account. GitHub OIDC supplies the temporary credentials.
