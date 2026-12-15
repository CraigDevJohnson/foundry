import json
import sys
from pathlib import Path


def host_plan(events):
    plan = None
    for event in events:
        if event["type"] == "diagnostic":
            print(event["diagnostic"]["summary"], file=sys.stderr)
        if event["type"] == "test_plan" and event["@testrun"] == "host_instance_settings":
            if plan is not None:
                sys.exit("Duplicate host_instance_settings plan")
            plan = event["test_plan"]
    if plan is None:
        sys.exit("Missing host_instance_settings plan")
    return plan


def command(document):
    step, = json.loads(document["content"])["mainSteps"]
    if step["action"] != "aws:runShellScript":
        sys.exit(f"Expected a shell command in {document['name']}")
    script, = step["inputs"]["runCommand"]
    return script


def heredoc(script, writer, tag):
    lines = script.splitlines(keepends=True)
    header = f"{writer} <<'{tag}'\n"
    if lines.count(header) != 1:
        sys.exit(f"Expected one heredoc for {writer}")
    start = lines.index(header) + 1
    try:
        end = lines.index(f"{tag}\n", start)
    except ValueError:
        sys.exit(f"Missing {tag} terminator for {writer}")
    body = "".join(lines[start:end])
    if not body.strip():
        sys.exit(f"Empty heredoc for {writer}")
    return body


def extract(root, plan):
    resources = {r["address"]: r["change"]["after"] for r in plan["resource_changes"]}
    user_data = resources["aws_instance.host"]["user_data"]
    (root / "user-data").write_text(user_data)
    units = root / "etc/systemd/system"
    for name, tag in [
        ("foundry.service", "UNIT"),
        ("certbot-renew.timer.d/override.conf", "TIMER"),
    ]:
        path = units / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(heredoc(user_data, f"cat >/etc/systemd/system/{name}", tag))

    # Bash and ShellCheck treat quoted heredocs as data, even when installed as scripts.
    stop = command(resources["aws_ssm_document.stop"])
    proxy = command(resources["aws_ssm_document.proxy_setup"])
    (root / "stop.sh").write_text(stop)
    (root / "proxy.sh").write_text(proxy)
    (root / "host-os-release").write_text(plan["variables"]["host_os_release"]["value"])
    (root / "patch.sh").write_text(command(resources["aws_ssm_document.patch"]))
    (root / "standalone-shutdown.sh").write_text(command(resources["aws_ssm_document.shutdown"]))
    shutdown = heredoc(stop, 'if ! cat >"$shutdown"', "FOUNDRY_SHUTDOWN_SCRIPT")
    (root / "shutdown.sh").write_text(shutdown)
    for name, tag in [
        ("foundry-proxy-setup", "FOUNDRY_PROXY_SETUP"),
        ("foundry-cert-deploy", "FOUNDRY_CERT_DEPLOY"),
    ]:
        script = heredoc(proxy, f"install_script /usr/local/sbin/{name}", tag)
        (root / f"{name}.sh").write_text(script)


if __name__ == "__main__":
    extract(Path(sys.argv[1]), host_plan(map(json.loads, sys.stdin)))
