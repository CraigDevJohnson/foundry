# What the GitHub Actions role that starts and stops the host may do
# (aws-design §5.6). The Host control workflow assumes foundry-host-control-ci
# through the workloads GitHub OIDC provider, which aws-setup owns, and only
# from this repository's foundry-host environment. infra/bootstrap makes the
# role and owns that trust (ADR 0007). This root sets its inline policy.

locals {
  host_control_role_name = "foundry-host-control-ci"
  backup_snapshots       = "arn:aws:ec2:${local.region}::snapshot/*"

  # The proxy document installs this commit's proxy scripts on the host
  # and runs the setup (ADR 0008).
  proxy_apply_script = templatefile("${path.module}/templates/foundry-proxy-apply.sh.tftpl", {
    proxy_options = file("${path.module}/templates/foundry-proxy-options.py")
    user_sampler  = file("${path.module}/templates/foundry-users.py")
    party_reader  = file("${path.module}/templates/foundry-party.cjs")
    party_export  = local.party_export_script
    proxy_setup   = file("${path.module}/templates/foundry-proxy-setup.sh")
    cert_deploy   = file("${path.module}/templates/foundry-cert-deploy.sh")
  })
}

# This root made the role before the deploy role existed. infra/bootstrap now
# owns it, so the first Deploy run forgets it here without deleting it.
removed {
  from = aws_iam_role.host_control

  lifecycle {
    destroy = false
  }
}

# A local stop can overlap a patch even though GitHub serializes its runs.
# The marker covers the gap between SSM returning and EC2 stopping the host.
resource "aws_ssm_document" "shutdown" {
  name            = "foundry-shutdown"
  document_type   = "Command"
  document_format = "JSON"

  content = jsonencode({
    schemaVersion = "2.2"
    description   = "Stop foundry.service, check for writers and listeners, then flush /foundry before the host stops"
    mainSteps = [{
      action = "aws:runShellScript"
      name   = "shutdownFoundry"
      inputs = {
        timeoutSeconds = "300"
        runCommand = [<<-SCRIPT
          #!/bin/bash
          exec 9>/run/foundry-stop.lock || exit 1
          if ! flock -n 9; then
            echo "Another stop or patch is running. Leaving the host on." >&2
            exit 1
          fi
          (
          ${chomp(local.shutdown_script)}
          ) 9>&- || exit 1
          : >/run/foundry-stop.requested || exit 1
        SCRIPT
        ]
      }
    }]
  })
}

resource "aws_ssm_document" "diagnose" {
  name            = "foundry-diagnose"
  document_type   = "Command"
  document_format = "JSON"

  content = jsonencode({
    schemaVersion = "2.2"
    description   = "Report Foundry host health without changing services or packages"
    mainSteps = [{
      action = "aws:runShellScript"
      name   = "diagnoseFoundry"
      inputs = {
        timeoutSeconds = "45"
        runCommand = [<<-SCRIPT
          #!/bin/bash
          exec /usr/bin/python3 -I -B - <<'FOUNDRY_DIAGNOSE'
          ${chomp(file("${path.module}/templates/foundry_diagnose.py"))}
          FOUNDRY_DIAGNOSE
        SCRIPT
        ]
      }
    }]
  })
}

# Sets up the reverse proxy on the host (ADR 0008) and brings its copies of
# the proxy scripts up to date: user data runs only at first boot, so this is
# how the proxy reached the host built before it, and how a change to the
# scripts reaches a built host. It has no parameters, so SendCommand callers
# can't change what runs. Foundry restarts only if its options change.
resource "aws_ssm_document" "proxy_setup" {
  name            = "foundry-proxy-setup"
  document_type   = "Command"
  document_format = "JSON"

  content = jsonencode({
    schemaVersion = "2.2"
    description   = "Install the reverse proxy scripts, set nginx up for https://foundry.craigdevjohnson.com and point Foundry at it"
    mainSteps = [{
      action = "aws:runShellScript"
      name   = "setUpProxy"
      inputs = {
        timeoutSeconds = "900"
        runCommand     = [local.proxy_apply_script]
      }
    }]
  })

  lifecycle {
    precondition {
      # The document writes each script out through a quoted heredoc that
      # ends at that line.
      condition = alltrue([
        for script, terminator in {
          "templates/foundry-proxy-options.py" = "FOUNDRY_PROXY_OPTIONS"
          "templates/foundry-proxy-setup.sh"   = "FOUNDRY_PROXY_SETUP"
          "templates/foundry-users.py"         = "FOUNDRY_USERS"
          "templates/foundry-party.cjs"        = "FOUNDRY_PARTY"
          "templates/foundry-party-export.py"  = "FOUNDRY_PARTY_EXPORT"
          "templates/foundry-cert-deploy.sh"   = "FOUNDRY_CERT_DEPLOY"
        } :
        endswith(file("${path.module}/${script}"), "\n") && !can(regex("(?m)^${terminator}$", file("${path.module}/${script}")))
      ])
      error_message = "Each script embedded in templates/foundry-proxy-apply.sh.tftpl must end with a newline and must not contain its own heredoc terminator (FOUNDRY_PROXY_OPTIONS, FOUNDRY_PROXY_SETUP, FOUNDRY_USERS, FOUNDRY_PARTY, FOUNDRY_PARTY_EXPORT or FOUNDRY_CERT_DEPLOY) on a line by itself."
    }
  }
}

resource "aws_ssm_document" "patch" {
  name            = "foundry-patch"
  document_type   = "Command"
  document_format = "JSON"

  content = jsonencode({
    schemaVersion = "2.2"
    description   = "Stop Foundry, update Amazon Linux to ${var.host_os_release} and schedule power-off"
    mainSteps = [{
      action = "aws:runShellScript"
      name   = "patchFoundryHost"
      inputs = {
        timeoutSeconds = "1200"
        runCommand = [templatefile("${path.module}/templates/foundry-patch.sh.tftpl", {
          host_os_release = var.host_os_release
          shutdown_script = local.shutdown_script
          power_off       = file("${path.module}/templates/foundry-power-off.sh")
        })]
      }
    }]
  })

  lifecycle {
    precondition {
      condition     = endswith(local.shutdown_script, "\n") && !can(regex("(?m)^FOUNDRY_SHUTDOWN_SCRIPT$", local.shutdown_script))
      error_message = "The embedded shutdown script must end in a newline and may not contain its own heredoc terminator."
    }
  }
}

data "aws_iam_policy_document" "host_control" {
  statement {
    sid       = "ReadHostAndBackups"
    actions   = ["ec2:DescribeInstances", "ec2:DescribeVolumes", "ec2:DescribeSnapshots"]
    resources = ["*"]

    condition {
      test     = "StringEquals"
      variable = "aws:RequestedRegion"
      values   = [local.region]
    }
  }

  statement {
    sid     = "SnapshotHostVolumes"
    actions = ["ec2:CreateSnapshots"]
    resources = [
      aws_instance.host.arn,
      "arn:aws:ec2:${local.region}:${local.workloads_account_id}:volume/${aws_instance.host.root_block_device[0].volume_id}",
      "arn:aws:ec2:${local.region}:${local.workloads_account_id}:volume/${aws_ebs_volume.data.id}",
    ]
  }

  statement {
    sid       = "CreateBackupPair"
    actions   = ["ec2:CreateSnapshots"]
    resources = [local.backup_snapshots]

    condition {
      test     = "StringLike"
      variable = "aws:RequestTag/foundry-request"
      values   = ["?*"]
    }
  }

  statement {
    sid       = "TagBackupOnCreate"
    actions   = ["ec2:CreateTags"]
    resources = [local.backup_snapshots]

    condition {
      test     = "StringEquals"
      variable = "ec2:CreateAction"
      values   = ["CreateSnapshots"]
    }

    condition {
      test     = "ForAllValues:StringEquals"
      variable = "aws:TagKeys"
      values   = ["Name", "project", "foundry-request"]
    }

    condition {
      test     = "Null"
      variable = "aws:TagKeys"
      values   = ["false"]
    }
  }

  statement {
    sid = "StartStopHost"
    actions = [
      "ec2:StartInstances",
      "ec2:StopInstances",
    ]
    resources = [aws_instance.host.arn]
  }

  # SendCommand needs both the target instance and the document.
  statement {
    sid     = "RunFoundryDocuments"
    actions = ["ssm:SendCommand"]
    resources = [
      aws_instance.host.arn,
      aws_ssm_document.shutdown.arn,
      aws_ssm_document.proxy_setup.arn,
      aws_ssm_document.diagnose.arn,
      "arn:aws:ssm:${local.region}:${local.workloads_account_id}:document/${aws_ssm_document.patch.name}",
    ]
  }

  # GetCommandInvocation has no resource-level permissions.
  statement {
    sid       = "ReadCommandResult"
    actions   = ["ssm:GetCommandInvocation"]
    resources = ["*"]
  }
}

resource "aws_iam_role_policy" "host_control" {
  name   = "foundry-host-control"
  role   = local.host_control_role_name
  policy = data.aws_iam_policy_document.host_control.json
}

resource "aws_iam_role_policies_exclusive" "host_control" {
  role_name    = local.host_control_role_name
  policy_names = [aws_iam_role_policy.host_control.name]
}

resource "aws_iam_role_policy_attachments_exclusive" "host_control" {
  role_name   = local.host_control_role_name
  policy_arns = []
}
