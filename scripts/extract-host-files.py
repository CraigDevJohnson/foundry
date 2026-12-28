import base64
import gzip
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


def heredoc(script, writer, tag, *, quoted=True):
    lines = script.splitlines(keepends=True)
    marker = f"'{tag}'" if quoted else tag
    header = f"{writer} <<{marker}\n"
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
    for address, resource in resources.items():
        if address.startswith("aws_ssm_document.") and len(resource["content"].encode()) > 64 * 1024:
            sys.exit(f"{address} exceeds the 64 KiB document limit")
    compressed = base64.b64decode(resources["aws_instance.host"]["user_data_base64"], validate=True)
    if len(compressed) > 16 * 1024:
        sys.exit("EC2 user data exceeds 16 KiB")
    user_data = gzip.decompress(compressed).decode("utf-8")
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
    programs = root / "usr/local/sbin"
    programs.mkdir(parents=True)
    for name, tag in [
        ("foundry-users", "USERS"),
        ("foundry-party.cjs", "PARTY"),
        ("foundry-party-export", "PARTY_EXPORT"),
    ]:
        program = heredoc(proxy, f"install_script /usr/local/sbin/{name}", f"FOUNDRY_{tag}")
        if heredoc(user_data, f"cat >/usr/local/sbin/{name}", tag) != program:
            sys.exit(f"First boot and Proxy install different copies of {name}")
        (programs / name).write_text(program)
        (programs / name).chmod(0o755)
    setup = heredoc(proxy, "install_script /usr/local/sbin/foundry-proxy-setup", "FOUNDRY_PROXY_SETUP")
    hook = heredoc(proxy, "install_script /usr/local/sbin/foundry-cert-deploy", "FOUNDRY_CERT_DEPLOY")
    (root / "foundry-proxy-setup.sh").write_text(setup)
    (root / "foundry-cert-deploy.sh").write_text(hook)
    service = heredoc(setup, "install_users_unit foundry-users.service", "SERVICE", quoted=False)
    timer = heredoc(setup, "install_users_unit foundry-users.timer", "TIMER")
    (units / "foundry-users.service").write_text(service.replace("$instance_id", "i-0123456789abcdef0"))
    (units / "foundry-users.timer").write_text(timer)


if __name__ == "__main__":
    extract(Path(sys.argv[1]), host_plan(map(json.loads, sys.stdin)))
