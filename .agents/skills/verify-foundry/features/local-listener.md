# The controller on your computer

The controller on your computer serves the status API on a local port with the operator's own AWS credentials and no sign-in, so it guards itself. It listens only on a loopback address, answers only requests addressed to this computer, and refuses a browser's cross-origin `POST`, while curl passes. A missing or invalid setting stops it before it serves.

## Sub-features

- `local-host-guard` answers `421` with `{"code":"not_local"}` to a request whose `Host` is not `localhost` or a loopback address, before any AWS call.
- `local-cross-origin` answers `403` to a `POST` a browser marks cross-site, or whose `Origin` is another site, and starts or stops nothing.
- `local-curl` lets a request with no browser headers through, and a same-origin one.
- `local-loopback-only` refuses to start on an address another computer could reach: exit status 1 and an `invalid_configuration` log line.
- `local-settings` refuses to start when `FOUNDRY_AWS_REGION`, `FOUNDRY_INSTANCE_ID` or `FOUNDRY_HTTPS_URL` is missing or invalid, or `FOUNDRY_SITE_ROLE_ARN` is not a role ARN, and names the setting.
- `local-caller` logs every start and stop on the local port as `caller=local`, with no Member.

## How to get to it (user POV)

- An operator runs `task run`, then asks the controller with curl on port 8083 of this computer. That port acts on the real host, with real credentials: never send it a request to verify. Drive this entry point with `control-foundry request`, which asks the run's own local port.
- A web page open in a browser on the same computer, while `task run` is serving. The page's scripts can send requests to the local port. Drive it with `control-foundry request` and the headers a browser adds.
- An operator starts the controller with `FOUNDRY_ADDR` or another setting changed. Drive it with `control-foundry cli` and `"$VF_CONTROLLER"`, never with `task run`.

## Driving it with control-foundry

Preconditions:

- A run is live and `control-foundry doctor` exits 0.
- `control-foundry world reset` has run, so the stand-in host is `stopped`.

- **Check before.** Check for a started host before any request. Run `control-foundry expect --label "local-cross-origin before" --world host=pending --calls StartInstances=1 --log start:outcome=started,caller=local`. It exits 1.
- **Cross-site POST.** Send the start a page on another site would send. Run `control-foundry request POST /server/start --header 'Sec-Fetch-Site: cross-site' --label local-cross-origin --expect-status 403 --expect-body 'cross-origin request detected' --expect-calls none`. It exits 0: 403 in plain text, and no AWS call.
- **Other origin.** Send the start with another site's `Origin`. Run `control-foundry request POST /server/start --header 'Origin: https://page.example' --label local-cross-origin --expect-status 403 --expect-body 'cross-origin request detected' --expect-calls none`. It exits 0.
- **Still stopped.** Read back that nothing changed. Run `control-foundry expect --label local-cross-origin --state stopped --world host=stopped --calls none`. It exits 0. This check is also true before the two requests: their own 403 steps are the proof that they were refused, and this one shows the host was left alone.
- **Host guard.** Address the request to another name. Run `control-foundry request GET /server --header 'Host: rebound.example:8083' --label local-host-guard --expect-status 421 --expect-code not_local --expect-header 'Cache-Control: no-store' --expect-calls none`. Run `control-foundry request GET /server --header 'Host: localhost:8083' --label local-host-guard --expect-status 200 --expect-state stopped`. Both exit 0.
- **Same origin passes.** Send the start a same-origin page would send. Run `control-foundry request POST /server/start --header 'Sec-Fetch-Site: same-origin' --label local-curl --expect-status 202 --expect-state starting --expect-calls StartInstances=1`. It exits 0.
- **Check after.** Repeat the first check. Run `control-foundry expect --label "local-cross-origin after" --world host=pending --calls StartInstances=1 --log start:outcome=started,caller=local`. It exits 0: only the request that passed the guard started the host, and it is logged as `caller=local`.
- **Caller.** Ask for a start again, naming a Member as the site would. Run `control-foundry request POST /server/start --header 'X-Lobby-Member: member@example.com' --label local-caller --expect-status 200 --expect-log start:outcome=unchanged,caller=local` and `control-foundry expect --label local-caller --log start:outcome=unchanged,caller=local --never-logged member@example.com`. Both exit 0: the local port logs `caller=local` and never the Member.
- **curl passes.** Ask with curl itself. Run `control-foundry cli --label local-curl --expect-exit 0 --expect-stdout '"state":"starting"' 'curl -sS "$VF_URL/server"'`. It exits 0.
- **Loopback only.** Start the controller on every address. Run `control-foundry cli --label local-loopback-only --timeout 10 --expect-exit 1 --expect-stderr invalid_configuration --expect-stderr 'must be a loopback address' 'FOUNDRY_AWS_REGION=us-west-2 FOUNDRY_INSTANCE_ID=i-0123456789abcdef0 FOUNDRY_HTTPS_URL=https://127.0.0.1:1/join FOUNDRY_ADDR=0.0.0.0:0 "$VF_CONTROLLER"'`. It exits 0: the controller ended with status 1 and never listened.
- **Missing setting.** Start it without the Region, without the instance and without the join page's address. Run `control-foundry cli --label local-settings --timeout 10 --expect-exit 1 --expect-stderr invalid_configuration --expect-stderr 'FOUNDRY_AWS_REGION must be a Region' 'FOUNDRY_ADDR=127.0.0.1:0 FOUNDRY_INSTANCE_ID=i-0123456789abcdef0 FOUNDRY_HTTPS_URL=https://127.0.0.1:1/join "$VF_CONTROLLER"'`, `control-foundry cli --label local-settings --timeout 10 --expect-exit 1 --expect-stderr invalid_configuration --expect-stderr 'FOUNDRY_INSTANCE_ID must be one EC2 instance ID' 'FOUNDRY_ADDR=127.0.0.1:0 FOUNDRY_AWS_REGION=us-west-2 FOUNDRY_HTTPS_URL=https://127.0.0.1:1/join "$VF_CONTROLLER"'` and `control-foundry cli --label local-settings --timeout 10 --expect-exit 1 --expect-stderr invalid_configuration --expect-stderr 'FOUNDRY_HTTPS_URL must be exactly https://host[:port]/join' 'FOUNDRY_ADDR=127.0.0.1:0 FOUNDRY_AWS_REGION=us-west-2 FOUNDRY_INSTANCE_ID=i-0123456789abcdef0 "$VF_CONTROLLER"'`. All exit 0.
- **Invalid setting.** Start it with a Region's name in words, with half an instance ID and with a plain `http` address. Run `control-foundry cli --label local-settings --timeout 10 --expect-exit 1 --expect-stderr invalid_configuration --expect-stderr 'FOUNDRY_AWS_REGION must be a Region' 'FOUNDRY_ADDR=127.0.0.1:0 FOUNDRY_AWS_REGION=Oregon FOUNDRY_INSTANCE_ID=i-0123456789abcdef0 FOUNDRY_HTTPS_URL=https://127.0.0.1:1/join "$VF_CONTROLLER"'`, `control-foundry cli --label local-settings --timeout 10 --expect-exit 1 --expect-stderr invalid_configuration --expect-stderr 'FOUNDRY_INSTANCE_ID must be one EC2 instance ID' 'FOUNDRY_ADDR=127.0.0.1:0 FOUNDRY_AWS_REGION=us-west-2 FOUNDRY_INSTANCE_ID=i-0123456789abc FOUNDRY_HTTPS_URL=https://127.0.0.1:1/join "$VF_CONTROLLER"'` and `control-foundry cli --label local-settings --timeout 10 --expect-exit 1 --expect-stderr invalid_configuration --expect-stderr 'FOUNDRY_HTTPS_URL must be exactly https://host[:port]/join' 'FOUNDRY_ADDR=127.0.0.1:0 FOUNDRY_AWS_REGION=us-west-2 FOUNDRY_INSTANCE_ID=i-0123456789abcdef0 FOUNDRY_HTTPS_URL=http://127.0.0.1:1/join "$VF_CONTROLLER"'`. All exit 0.
- **Invalid site role.** Start it with a role name instead of an ARN. Run `control-foundry cli --label local-settings --timeout 10 --expect-exit 1 --expect-stderr 'FOUNDRY_SITE_ROLE_ARN must be an IAM role ARN' 'FOUNDRY_ADDR=127.0.0.1:0 FOUNDRY_AWS_REGION=us-west-2 FOUNDRY_INSTANCE_ID=i-0123456789abcdef0 FOUNDRY_HTTPS_URL=https://127.0.0.1:1/join FOUNDRY_SITE_ROLE_ARN=site-dev-server "$VF_CONTROLLER"'`. It exits 0.

## Gotchas

- With every setting valid, `"$VF_CONTROLLER"` listens and never exits, and `cli` stops it after its timeout with exit status 124. Use it here only with one invalid setting, and keep `--timeout 10`, so a guard that stopped working is cut off after 10 seconds.
- Always give `FOUNDRY_ADDR` port 0: `127.0.0.1:0`, or `0.0.0.0:0` for the loopback check. With no `FOUNDRY_ADDR`, a controller that did start would listen on `127.0.0.1:8083`, the port `task run` uses. With port 0 it takes a port nobody else has.
- A controller started through `cli` gets the stand-in AWS endpoint and stand-in credentials, like the run's own two. It can't reach AWS even if it does start.
- The cross-origin `403` comes from Go's `http.CrossOriginProtection`: its body is plain text, not JSON, it has no `Cache-Control` header, and the controller writes no log line for it. The `403` and its body on the request's own step are the only signs of it.
- The guards read headers only. The `request` command always connects to `127.0.0.1`; `--header 'Host: ...'` changes what the request claims, not where it goes.
- None of these guards exist on Lambda: the `invoke` command reaches the routes directly. There the `AWS_IAM` Function URL is the gate, and that is not covered.
- A setting given on the command line reaches only that one controller. The run's own two controllers keep the settings launch gave them.
