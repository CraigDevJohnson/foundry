# Offline plan checks. The provider is mocked, so no AWS credentials or calls
# are needed: run `tofu -chdir=infra test` after `init -backend=false`.

mock_provider "aws" {
  mock_resource "aws_s3_bucket" {
    defaults = {
      arn = "arn:aws:s3:::foundry-tofu-state-793680745829"
    }
  }

  mock_resource "aws_iam_role" {
    defaults = {
      arn = "arn:aws:iam::793680745829:role/mock"
    }
  }

  mock_data "aws_iam_policy_document" {
    defaults = {
      json = "{\"Version\":\"2012-10-17\",\"Statement\":[]}"
    }
  }

  mock_data "aws_vpc" {
    defaults = {
      id = "vpc-033b6d36d513f2b49"
    }
  }

  mock_data "aws_subnet" {
    defaults = {
      id                = "subnet-09419fb2922a65f2a"
      availability_zone = "us-west-2a"
    }
  }

  mock_resource "aws_ebs_volume" {
    defaults = {
      id = "vol-0123456789abcdef0"
    }
  }

  mock_resource "aws_dlm_lifecycle_policy" {
    defaults = {
      id = "policy-0123456789abcdef0"
    }
  }

  mock_resource "aws_instance" {
    defaults = {
      id  = "i-0123456789abcdef0"
      arn = "arn:aws:ec2:us-west-2:793680745829:instance/i-0123456789abcdef0"
    }
  }

  mock_resource "aws_cloudwatch_log_group" {
    defaults = {
      arn = "arn:aws:logs:us-west-2:793680745829:log-group:/aws/lambda/foundry-mock-controller"
    }
  }

  mock_resource "aws_lambda_function" {
    defaults = {
      arn = "arn:aws:lambda:us-west-2:793680745829:function:foundry-mock-controller"
    }
  }

  mock_resource "aws_cloudwatch_event_rule" {
    defaults = {
      arn = "arn:aws:events:us-west-2:793680745829:rule/foundry-mock-rule"
    }
  }

  mock_resource "aws_lambda_function_url" {
    defaults = {
      function_url = "https://mock.lambda-url.us-west-2.on.aws/"
    }
  }
}

# The controller's zip comes from `task build`, which the offline checks don't
# run. The fixture stands in for it.
variables {
  controller_package_path = "tests/fixtures/bootstrap.zip"
}

run "state_bucket_is_tls_only" {
  command = plan

  assert {
    condition = anytrue([
      for c in data.aws_iam_policy_document.state_tls_only.statement[0].condition :
      c.test == "Bool" && c.variable == "aws:SecureTransport" && contains(tolist(c.values), "false")
    ]) && data.aws_iam_policy_document.state_tls_only.statement[0].effect == "Deny"
    error_message = "The state bucket policy must deny requests without TLS."
  }
}

# --- Workloads host ---

run "security_group_opens_only_player_ports" {
  command = plan

  assert {
    condition = toset([
      for r in aws_vpc_security_group_ingress_rule.public :
      "${r.ip_protocol}/${r.from_port}-${r.to_port}/${r.cidr_ipv4}"
      ]) == toset([
      "tcp/80-80/0.0.0.0/0",
      "tcp/443-443/0.0.0.0/0",
    ]) && length(aws_vpc_security_group_ingress_rule.public) == 2
    error_message = "Ingress must be exactly 80/tcp and 443/tcp from 0.0.0.0/0: no SSH, no /32 rule, and no 30000 (Foundry is reached only through nginx, ADR 0008)."
  }

  assert {
    condition = alltrue([
      for r in aws_vpc_security_group_ingress_rule.public :
      r.cidr_ipv6 == null && r.prefix_list_id == null && r.referenced_security_group_id == null
    ])
    error_message = "Ingress rules must have no other sources."
  }

  assert {
    condition = (
      aws_vpc_security_group_egress_rule.all_ipv4.ip_protocol == "-1" &&
      aws_vpc_security_group_egress_rule.all_ipv4.cidr_ipv4 == "0.0.0.0/0"
    )
    error_message = "The explicit allow-all IPv4 egress rule must exist, or first-boot user data has no network."
  }

  assert {
    condition     = data.aws_subnet.host.availability_zone_id == "usw2-az2" && data.aws_subnet.host.default_for_az
    error_message = "The host subnet must be the default subnet in usw2-az2."
  }
}

run "host_role_is_least_privilege" {
  command = plan

  assert {
    condition     = aws_iam_role_policy_attachments_exclusive.host.policy_arns == toset(["arn:aws:iam::aws:policy/AmazonSSMManagedEC2InstanceDefaultPolicy"])
    error_message = "The host role keeps only the SSM default instance policy, never AmazonSSMManagedInstanceCore."
  }

  assert {
    condition = alltrue(flatten([
      for s in data.aws_iam_policy_document.host.statement : [
        for a in s.actions : !startswith(lower(a), "kms:") && !strcontains(a, "*")
      ]
    ]))
    error_message = "The host role must have no kms actions and no action wildcards."
  }

  assert {
    condition = alltrue(flatten([
      for s in data.aws_iam_policy_document.host.statement : [
        for r in s.resources : r != "*"
      ]
    ]))
    error_message = "The host role must grant nothing on *."
  }

  assert {
    condition = alltrue(flatten([
      for s in data.aws_iam_policy_document.host.statement : [
        for r in s.resources : can(regex("^arn:aws:ssm:us-west-2:793680745829:parameter/foundry(/\\*)?$", r))
      ] if anytrue([for a in s.actions : startswith(a, "ssm:")])
    ]))
    error_message = "ssm:GetParameter* must be scoped to parameter/foundry and parameter/foundry/*."
  }

  assert {
    condition = length(data.aws_iam_policy_document.host.statement) == 3 && anytrue([
      for s in data.aws_iam_policy_document.host.statement :
      s.actions == toset(["ec2:CreateTags"]) &&
      s.resources == toset(["arn:aws:ec2:us-west-2:793680745829:instance/*"]) &&
      alltrue([
        for want in [
          ["ArnEquals", "ec2:SourceInstanceARN", ["arn:aws:ec2:us-west-2:793680745829:instance/&{ec2:InstanceID}"]],
          ["StringEquals", "aws:ResourceTag/project", ["foundry"]],
          ["ForAllValues:StringEquals", "aws:TagKeys", ["foundry:users", "foundry:world"]],
          ["Null", "aws:TagKeys", ["false"]],
          ] : anytrue([
            for c in s.condition : c.test == want[0] && c.variable == want[1] && toset(c.values) == toset(want[2])
        ])
      ])
    ])
    error_message = "The host may publish only the users and world tags on its own Foundry instance."
  }

  assert {
    condition = jsonencode([
      for s in data.aws_iam_policy_document.host.statement : {
        effect     = coalesce(s.effect, "Allow")
        actions    = sort(s.actions)
        resources  = sort(s.resources)
        conditions = { for c in s.condition : c.variable => [c.test, sort(c.values)] }
      } if anytrue([for a in s.actions : startswith(lower(a), "s3:")])
      ]) == jsonencode([{
        effect    = "Allow"
        actions   = ["s3:DeleteObject", "s3:PutObject"]
        resources = ["arn:aws:s3:::foundry-party-793680745829/exports/current/*"]
        conditions = {
          "ec2:SourceInstanceARN"    = ["ArnLike", ["arn:aws:ec2:us-west-2:793680745829:instance/*"]]
          "aws:Ec2InstanceSourceVpc" = ["StringEquals", [data.aws_vpc.default.id]]
          "aws:PrincipalTag/project" = ["StringEquals", ["foundry"]]
        }
    }])
    error_message = "Only Foundry role credentials issued to EC2 in the host VPC, account and Region may write and delete exports/current/."
  }

  assert {
    condition     = one(data.aws_iam_policy_document.host_trust.statement[0].principals).identifiers == toset(["ec2.amazonaws.com"])
    error_message = "The host role must trust only EC2."
  }

  assert {
    condition     = toset(aws_iam_role_policies_exclusive.host.policy_names) == toset(["foundry-host"])
    error_message = "The host role's exclusive inline list must hold only foundry-host."
  }
}

run "host_instance_settings" {
  command = plan

  assert {
    condition     = aws_instance.host.user_data_base64 == base64gzip(local.user_data)
    error_message = "The host must receive the tested cloud-init script as gzip."
  }

  assert {
    condition     = aws_instance.host.instance_type == "t4g.small" && aws_instance.host.ami == "ami-0baa3cf0d687ee495"
    error_message = "The host is a t4g.small on the committed AL2023 arm64 AMI."
  }

  assert {
    condition     = aws_instance.host.instance_initiated_shutdown_behavior == "stop"
    error_message = "A power-off from inside the host must stop it, never terminate it: the foundry-stop document powers it off."
  }

  assert {
    condition = (
      aws_instance.host.metadata_options[0].http_tokens == "required" &&
      aws_instance.host.metadata_options[0].http_put_response_hop_limit == 1
    )
    error_message = "IMDSv2 must be required, with a hop limit of 1."
  }

  assert {
    condition = (
      aws_instance.host.root_block_device[0].encrypted &&
      aws_instance.host.root_block_device[0].volume_type == "gp3" &&
      aws_instance.host.root_block_device[0].volume_size == 10
    )
    error_message = "The root volume must be an encrypted 10 GiB gp3 volume."
  }

  assert {
    condition = alltrue([
      strcontains(local.user_data, "dnf install -y nodejs24 certbot nginx"),
      strcontains(local.user_data, "DATA_DEVICE='/dev/disk/by-id/nvme-Amazon_Elastic_Block_Store_vol0123456789abcdef0'"),
      strcontains(local.user_data, "echo \"$DATA_DEVICE /foundry ext4 defaults,nofail 0 2\" >>/etc/fstab"),
      strcontains(local.user_data, "ExecStart=/usr/bin/node-24 /foundry/foundryvtt/main.js"),
      strcontains(local.user_data, "OnCalendar=*-*-* 10:00:00 UTC\nPersistent=true\nRandomizedDelaySec=15m\n"),
      strcontains(local.user_data, "systemctl enable --now certbot-renew.timer"),
      strcontains(local.user_data, "/etc/letsencrypt/renewal-hooks/deploy/foundry.sh"),
      strcontains(local.user_data, "\nRestart=on-failure\nRestartSec=5\n"),
      # The reverse proxy (ADR 0008): the setup script is installed and run at
      # first boot, proxies to Foundry's port, and the deploy hook reloads
      # nginx instead of restarting Foundry.
      strcontains(split("\n/usr/local/sbin/foundry-proxy-setup\n", local.user_data)[0], "cat >/usr/local/sbin/foundry-proxy-options <<'PROXY_OPTIONS'\n${file("templates/foundry-proxy-options.py")}PROXY_OPTIONS\n"),
      strcontains(local.user_data, "python3 /usr/local/sbin/foundry-proxy-options check \"$options_json\""),
      strcontains(local.user_data, "cat >/usr/local/sbin/foundry-proxy-setup <<'PROXY'\n${file("templates/foundry-proxy-setup.sh")}PROXY\n"),
      strcontains(local.user_data, "\n/usr/local/sbin/foundry-proxy-setup\n"),
      strcontains(local.user_data, "proxy_pass http://127.0.0.1:30000;"),
      strcontains(local.user_data, "listen 443 ssl;"),
      strcontains(local.user_data, "proxy_set_header Upgrade \\$http_upgrade;"),
      strcontains(local.user_data, "location /.well-known/acme-challenge/ {"),
      strcontains(local.user_data, "cat >/usr/local/sbin/foundry-cert-deploy <<'HOOK'\n${file("templates/foundry-cert-deploy.sh")}HOOK\n"),
      strcontains(local.user_data, "systemctl reload nginx"),
    ])
    error_message = "User data must install Node.js 24, certbot and nginx, the fstab entry for the data volume ID, the unit with Restart=on-failure, the timer override that catches up a missed run at boot, the proxy options helper before the proxy setup script (run at first boot, proxying 443 to Foundry's 30000 with WebSocket upgrades and certbot's webroot) and the deploy hook that reloads nginx."
  }

  assert {
    condition = !anytrue([
      strcontains(local.user_data, "ExecStartPre"),
      strcontains(local.user_data, "mkfs"),
      can(regex("(?m)\\benable\\b[^\\n]*[[:space:]\"'/]foundry(\\.service)?([^A-Za-z0-9_@.-]|$)", local.user_data)),
      strcontains(local.user_data, "multi-user.target.wants/foundry.service"),
      strcontains(local.user_data, "Restart=no"),
      strcontains(local.user_data, "LABEL=foundry-data /foundry"),
      strcontains(local.user_data, "systemctl try-restart foundry.service"),
      strcontains(local.user_data, "Config/foundry.pem"),
    ])
    error_message = "User data must not keep the preflight line or Restart=no, mount /foundry by label, format a disk, enable Foundry before the restore, or have the deploy hook restart Foundry or copy the certificate into Config (nginx serves it, ADR 0008)."
  }
}

run "data_volume_is_kept_with_the_host" {
  command = plan

  assert {
    condition = (
      aws_ebs_volume.data.size == 20 &&
      aws_ebs_volume.data.type == "gp3" &&
      aws_ebs_volume.data.encrypted &&
      aws_ebs_volume.data.tags["Name"] == "foundry-data"
    )
    error_message = "The data volume must be an encrypted 20 GiB gp3 volume named foundry-data."
  }

  assert {
    condition     = aws_ebs_volume.data.availability_zone == data.aws_subnet.host.availability_zone
    error_message = "The data volume must be in the host's Availability Zone."
  }

  assert {
    condition = (
      aws_volume_attachment.data.device_name == "/dev/sdf" &&
      aws_volume_attachment.data.stop_instance_before_detaching
    )
    error_message = "The data volume attaches on /dev/sdf and detaches only from a stopped instance."
  }
}

run "workloads_snapshot_policy" {
  command = plan

  assert {
    condition = (
      aws_dlm_lifecycle_policy.host.state == "ENABLED" &&
      aws_dlm_lifecycle_policy.host.policy_details[0].resource_types == tolist(["VOLUME"]) &&
      aws_dlm_lifecycle_policy.host.policy_details[0].target_tags == tomap({ project = "foundry" })
    )
    error_message = "The workloads snapshot policy must be enabled and target volumes tagged project=foundry."
  }

  assert {
    condition = jsonencode([
      for s in aws_dlm_lifecycle_policy.host.policy_details[0].schedule : {
        name     = s.name
        copy     = s.copy_tags
        time     = try(s.create_rule[0].times[0], null)
        interval = s.create_rule[0].interval
        cron     = s.create_rule[0].cron_expression
        keep     = s.retain_rule[0].count
      }
      ]) == jsonencode([
      { name = "daily", copy = true, time = "10:00", interval = 24, cron = null, keep = 7 },
      { name = "weekly", copy = true, time = null, interval = null, cron = "cron(0 11 ? * SUN *)", keep = 4 },
      { name = "monthly", copy = true, time = null, interval = null, cron = "cron(0 12 1 * ? *)", keep = 6 },
    ])
    error_message = "Expected 7 daily snapshots at 10:00 UTC, 4 weekly on Sundays at 11:00 UTC, and 6 monthly on the first at 12:00 UTC, all with copied tags."
  }

  assert {
    condition = jsonencode({
      for c in data.aws_iam_policy_document.host_dlm_trust.statement[0].condition : c.variable => [c.test, c.values]
      }) == jsonencode({
      "aws:SourceAccount" = ["StringEquals", ["793680745829"]]
      "aws:SourceArn"     = ["ArnLike", ["arn:aws:dlm:us-west-2:793680745829:policy/*"]]
    })
    error_message = "The workloads DLM role must trust only DLM policies in the workloads account."
  }
}

run "status_alarm_targets_workloads_alerts" {
  command = plan

  assert {
    condition = (
      aws_cloudwatch_metric_alarm.host_status_check.metric_name == "StatusCheckFailed" &&
      aws_cloudwatch_metric_alarm.host_status_check.alarm_actions == toset(["arn:aws:sns:us-west-2:793680745829:alerts"])
    )
    error_message = "D18: the StatusCheckFailed alarm notifies the workloads alerts topic."
  }
}

run "operational_alarms" {
  command = plan

  assert {
    condition = (
      aws_cloudwatch_metric_alarm.snapshots_missing.alarm_name == "foundry-snapshots-missing" &&
      aws_cloudwatch_metric_alarm.snapshots_missing.namespace == "AWS/EBS" &&
      aws_cloudwatch_metric_alarm.snapshots_missing.metric_name == "SnapshotsCreateCompleted" &&
      aws_cloudwatch_metric_alarm.snapshots_missing.dimensions == tomap({ DLMPolicyId = aws_dlm_lifecycle_policy.host.id }) &&
      aws_cloudwatch_metric_alarm.snapshots_missing.statistic == "Sum" &&
      aws_cloudwatch_metric_alarm.snapshots_missing.period == 86400 &&
      aws_cloudwatch_metric_alarm.snapshots_missing.evaluation_periods == 1 &&
      aws_cloudwatch_metric_alarm.snapshots_missing.evaluation_window[0].wall_clock_window[0].timezone == "UTC" &&
      aws_cloudwatch_metric_alarm.snapshots_missing.threshold == 2 &&
      aws_cloudwatch_metric_alarm.snapshots_missing.comparison_operator == "LessThanThreshold" &&
      aws_cloudwatch_metric_alarm.snapshots_missing.treat_missing_data == "breaching"
    )
    error_message = "A UTC day with fewer than two completed policy snapshots, including no data, must alert."
  }

  assert {
    condition = (
      aws_cloudwatch_metric_alarm.host_running_long.alarm_name == "foundry-host-running-long" &&
      aws_cloudwatch_metric_alarm.host_running_long.namespace == "AWS/EC2" &&
      aws_cloudwatch_metric_alarm.host_running_long.metric_name == "StatusCheckFailed" &&
      aws_cloudwatch_metric_alarm.host_running_long.dimensions == tomap({ InstanceId = aws_instance.host.id }) &&
      aws_cloudwatch_metric_alarm.host_running_long.statistic == "SampleCount" &&
      aws_cloudwatch_metric_alarm.host_running_long.period == 3600 &&
      aws_cloudwatch_metric_alarm.host_running_long.evaluation_periods == 12 &&
      aws_cloudwatch_metric_alarm.host_running_long.datapoints_to_alarm == 12 &&
      aws_cloudwatch_metric_alarm.host_running_long.evaluation_window[0].wall_clock_window[0].timezone == "UTC" &&
      aws_cloudwatch_metric_alarm.host_running_long.threshold == 60 &&
      aws_cloudwatch_metric_alarm.host_running_long.comparison_operator == "GreaterThanOrEqualToThreshold" &&
      aws_cloudwatch_metric_alarm.host_running_long.treat_missing_data == "notBreaching"
    )
    error_message = "Only 12 consecutive complete hours with 60 EC2 status samples each may trigger the long-running host alarm."
  }

  assert {
    condition = alltrue([
      for env in ["dev", "prod"] : (
        aws_lambda_function.controller[env].logging_config[0].log_format == "Text" &&
        aws_cloudwatch_metric_alarm.controller_change_failed[env].alarm_name == "foundry-${env}-controller-change-failed" &&
        aws_cloudwatch_metric_alarm.controller_change_failed[env].namespace == "Foundry" &&
        aws_cloudwatch_metric_alarm.controller_change_failed[env].metric_name == "ChangeFailed" &&
        aws_cloudwatch_metric_alarm.controller_change_failed[env].dimensions == tomap({ FunctionName = "foundry-${env}-controller" }) &&
        aws_cloudwatch_metric_alarm.controller_change_failed[env].statistic == "Sum" &&
        aws_cloudwatch_metric_alarm.controller_change_failed[env].period == 300 &&
        aws_cloudwatch_metric_alarm.controller_change_failed[env].evaluation_periods == 1 &&
        aws_cloudwatch_metric_alarm.controller_change_failed[env].threshold == 1 &&
        aws_cloudwatch_metric_alarm.controller_change_failed[env].comparison_operator == "GreaterThanOrEqualToThreshold" &&
        aws_cloudwatch_metric_alarm.controller_change_failed[env].treat_missing_data == "notBreaching"
      )
    ])
    error_message = "Each controller must alert on its own first failed change in five minutes."
  }

  assert {
    condition = alltrue([
      for alarm in concat([
        aws_cloudwatch_metric_alarm.snapshots_missing,
        aws_cloudwatch_metric_alarm.host_running_long,
        aws_cloudwatch_metric_alarm.idle_check_failed,
        ], values(aws_cloudwatch_metric_alarm.controller_change_failed)) : (
        alarm.actions_enabled &&
        alarm.alarm_actions == toset(["arn:aws:sns:us-west-2:793680745829:alerts"]) &&
        alarm.ok_actions == alarm.alarm_actions &&
        try(length(alarm.insufficient_data_actions), 0) == 0
      )
    ])
    error_message = "Operational alarms must notify only the workloads alerts topic on alarm and recovery."
  }
}

# --- GitHub Actions host control ---

# infra/bootstrap makes the role and owns its trust policy, which its tests
# check (ADR 0007).
run "host_control_role_is_least_privilege" {
  command = plan

  override_resource {
    target = aws_ssm_document.shutdown
    values = { arn = "arn:aws:ssm:us-west-2:793680745829:document/foundry-shutdown" }
  }

  override_resource {
    target = aws_ssm_document.proxy_setup
    values = { arn = "arn:aws:ssm:us-west-2:793680745829:document/foundry-proxy-setup" }
  }

  override_resource {
    target = aws_ssm_document.diagnose
    values = { arn = "arn:aws:ssm:us-west-2:793680745829:document/foundry-diagnose" }
  }

  assert {
    condition = (
      aws_iam_role_policy.host_control.role == "foundry-host-control-ci" &&
      toset(aws_iam_role_policies_exclusive.host_control.policy_names) == toset(["foundry-host-control"]) &&
      aws_iam_role_policies_exclusive.host_control.role_name == "foundry-host-control-ci" &&
      length(aws_iam_role_policy_attachments_exclusive.host_control.policy_arns) == 0
    )
    error_message = "foundry-host-control-ci keeps only its own inline policy and no managed policies."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.host_control.statement :
      !contains(s.resources, "*") || s.actions == toset(["ssm:GetCommandInvocation"]) || (
        s.actions == toset(["ec2:DescribeInstances", "ec2:DescribeVolumes", "ec2:DescribeSnapshots"]) &&
        anytrue([for c in s.condition : c.test == "StringEquals" && c.variable == "aws:RequestedRegion" && toset(c.values) == toset(["us-west-2"])])
      )
    ])
    error_message = "Only the read actions without resource-level permissions may use a * resource."
  }

  assert {
    condition = toset(flatten([for s in data.aws_iam_policy_document.host_control.statement : tolist(s.actions)])) == toset([
      "ec2:DescribeInstances", "ec2:DescribeVolumes", "ec2:DescribeSnapshots", "ec2:StartInstances", "ec2:StopInstances",
      "ec2:CreateSnapshots", "ec2:CreateTags", "ssm:SendCommand", "ssm:GetCommandInvocation",
    ])
    error_message = "Host control needs only power, snapshot pair, and fixed command access. It cannot delete or share backups."
  }

  assert {
    condition = toset(flatten([
      for s in data.aws_iam_policy_document.host_control.statement : tolist(s.resources) if contains(s.actions, "ec2:CreateSnapshots")
      ])) == toset([
      aws_instance.host.arn,
      "arn:aws:ec2:us-west-2:793680745829:volume/${aws_instance.host.root_block_device[0].volume_id}",
      "arn:aws:ec2:us-west-2:793680745829:volume/${aws_ebs_volume.data.id}",
      "arn:aws:ec2:us-west-2::snapshot/*",
    ])
    error_message = "Back up only the current Foundry instance, its root and data volumes, to snapshots in us-west-2."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.host_control.statement :
      (!contains(s.actions, "ec2:CreateSnapshots") || !contains(s.resources, "arn:aws:ec2:us-west-2::snapshot/*") ||
      anytrue([for c in s.condition : c.test == "StringLike" && c.variable == "aws:RequestTag/foundry-request" && toset(c.values) == toset(["?*"])])) &&
      (!contains(s.actions, "ec2:CreateTags") || (
        s.resources == toset(["arn:aws:ec2:us-west-2::snapshot/*"]) &&
        anytrue([for c in s.condition : c.test == "StringEquals" && c.variable == "ec2:CreateAction" && toset(c.values) == toset(["CreateSnapshots"])]) &&
        anytrue([for c in s.condition : c.test == "Null" && c.variable == "aws:TagKeys" && toset(c.values) == toset(["false"])]) &&
        anytrue([for c in s.condition : c.test == "ForAllValues:StringEquals" && c.variable == "aws:TagKeys" && toset(c.values) == toset(["Name", "project", "foundry-request"])])
      ))
    ])
    error_message = "Snapshot creation needs the request ID. Tagging requires a nonempty list of permitted keys during CreateSnapshots."
  }

  assert {
    condition = toset(flatten([
      for s in data.aws_iam_policy_document.host_control.statement :
      tolist(s.resources) if contains(tolist(s.actions), "ssm:SendCommand")
      ])) == toset([
      aws_instance.host.arn,
      "arn:aws:ssm:us-west-2:793680745829:document/foundry-shutdown",
      "arn:aws:ssm:us-west-2:793680745829:document/foundry-proxy-setup",
      "arn:aws:ssm:us-west-2:793680745829:document/foundry-diagnose",
      "arn:aws:ssm:us-west-2:793680745829:document/foundry-patch",
    ])
    error_message = "Host control may send only shutdown, proxy setup, diagnose and patch to the Foundry instance."
  }

  assert {
    condition = alltrue([
      for d in [aws_ssm_document.shutdown, aws_ssm_document.proxy_setup, aws_ssm_document.diagnose, aws_ssm_document.patch] :
      d.document_type == "Command" && !strcontains(d.content, "\"parameters\"")
    ])
    error_message = "All Host control documents must be Command documents with no parameters."
  }

  # The proxy document (ADR 0008) carries this commit's proxy scripts and
  # runs the setup, then points Foundry at the proxy and checks /join on the
  # host; it restarts Foundry only when its options change.
  assert {
    condition = (
      jsondecode(aws_ssm_document.proxy_setup.content).mainSteps[0].inputs.runCommand == [
        templatefile("templates/foundry-proxy-apply.sh.tftpl", {
          proxy_options = file("templates/foundry-proxy-options.py")
          proxy_setup   = file("templates/foundry-proxy-setup.sh")
          user_sampler  = file("templates/foundry-users.py")
          party_reader  = file("templates/foundry-party.cjs")
          party_export  = replace(file("templates/foundry-party-export.py"), "@PARTY_BUCKET@", "foundry-party-793680745829")
          cert_deploy   = file("templates/foundry-cert-deploy.sh")
        })
      ] &&
      jsondecode(aws_ssm_document.proxy_setup.content).mainSteps[0].inputs.timeoutSeconds == "900" &&
      strcontains(
        split("\n/usr/local/sbin/foundry-proxy-setup\n", jsondecode(aws_ssm_document.proxy_setup.content).mainSteps[0].inputs.runCommand[0])[0],
        "install_script /usr/local/sbin/foundry-proxy-options <<'FOUNDRY_PROXY_OPTIONS'\n${file("templates/foundry-proxy-options.py")}FOUNDRY_PROXY_OPTIONS\n"
      ) &&
      alltrue([
        for wanted in [
          "install_script /usr/local/sbin/foundry-proxy-setup <<'FOUNDRY_PROXY_SETUP'\n${file("templates/foundry-proxy-setup.sh")}FOUNDRY_PROXY_SETUP\n",
          "install_script /usr/local/sbin/foundry-cert-deploy <<'FOUNDRY_CERT_DEPLOY'\n${file("templates/foundry-cert-deploy.sh")}FOUNDRY_CERT_DEPLOY\n",
          "\n/usr/local/sbin/foundry-proxy-setup\n",
          "changed=$(python3 /usr/local/sbin/foundry-proxy-options repair \"$options\")",
          "if [ \"$changed\" = changed ]; then\n  echo \"== foundry.service restart\"\n  systemctl restart foundry.service\nfi\n",
          "certbot renew --dry-run\n",
          "--resolve \"$hostname:443:127.0.0.1\" \"https://$hostname/join\"",
        ] :
        strcontains(jsondecode(aws_ssm_document.proxy_setup.content).mainSteps[0].inputs.runCommand[0], wanted)
      ])
    )
    error_message = "foundry-proxy-setup must install the proxy scripts from this commit, including the options helper before setup, run the setup, set Foundry's proxy options (restarting it only on a change), test the renewal and check /join through nginx on the host, within 900 seconds."
  }
}

run "patch_rejects_a_moving_release" {
  command = plan
  variables {
    host_os_release = "latest"
  }
  expect_failures = [var.host_os_release]
}

run "patch_uses_the_reviewed_release_and_shutdown" {
  command = plan
  variables {
    host_os_release = "2023.12.20260928"
  }

  assert {
    condition = (
      aws_ssm_document.patch.name == "foundry-patch" &&
      length(jsondecode(aws_ssm_document.patch.content).mainSteps) == 1 &&
      jsondecode(aws_ssm_document.patch.content).mainSteps[0].action == "aws:runShellScript" &&
      jsondecode(aws_ssm_document.patch.content).mainSteps[0].inputs.timeoutSeconds == "1200" &&
      jsondecode(aws_ssm_document.patch.content).mainSteps[0].inputs.runCommand == [
        templatefile("templates/foundry-patch.sh.tftpl", {
          host_os_release = "2023.12.20260928"
          shutdown_script = file("templates/foundry-shutdown.sh")
          power_off       = file("templates/foundry-power-off.sh")
        })
      ]
    )
    error_message = "The single patch command must embed the reviewed release, shutdown checks and delayed power-off."
  }
}

run "diagnose_only_reads_host_facts" {
  command = plan

  assert {
    condition = (
      aws_ssm_document.diagnose.name == "foundry-diagnose" &&
      length(jsondecode(aws_ssm_document.diagnose.content).mainSteps) == 1 &&
      jsondecode(aws_ssm_document.diagnose.content).mainSteps[0].action == "aws:runShellScript" &&
      jsondecode(aws_ssm_document.diagnose.content).mainSteps[0].inputs.timeoutSeconds == "45" &&
      jsondecode(aws_ssm_document.diagnose.content).mainSteps[0].inputs.runCommand == [
        "#!/bin/bash\nexec /usr/bin/python3 -I -B - <<'FOUNDRY_DIAGNOSE'\n${chomp(file("templates/foundry_diagnose.py"))}\nFOUNDRY_DIAGNOSE\n"
      ] &&
      !contains(split("\n", file("templates/foundry_diagnose.py")), "FOUNDRY_DIAGNOSE")
    )
    error_message = "Diagnose must run only the shipped collector, with a bounded timeout and an intact quoted heredoc."
  }

  assert {
    condition = !can(regex(
      "(?i)\\b(start|stop|restart|rm|install|upgrade)\\b",
      jsondecode(aws_ssm_document.diagnose.content).mainSteps[0].inputs.runCommand[0]
    ))
    error_message = "Diagnose cannot change service state, remove files, or install or upgrade packages."
  }
}

run "host_installs_the_sampler" {
  command = plan

  assert {
    condition = (
      strcontains(split("\n/usr/local/sbin/foundry-proxy-setup\n", local.user_data)[0], "cat >/usr/local/sbin/foundry-users <<'USERS'\n${file("templates/foundry-users.py")}USERS\n") &&
      strcontains(split("\n/usr/local/sbin/foundry-proxy-setup\n", jsondecode(aws_ssm_document.proxy_setup.content).mainSteps[0].inputs.runCommand[0])[0], "install_script /usr/local/sbin/foundry-users <<'FOUNDRY_USERS'\n${file("templates/foundry-users.py")}FOUNDRY_USERS\n") &&
      alltrue([for line in [
        "ExecStart=/usr/bin/python3 -I -B /usr/local/sbin/foundry-users $instance_id",
        "DynamicUser=yes",
        "RuntimeDirectory=foundry-users",
        "RuntimeDirectoryPreserve=yes",
        "OnUnitActiveSec=10s",
        "systemctl enable --now foundry-users.timer",
      ] : strcontains(file("templates/foundry-proxy-setup.sh"), "\n${line}\n")])
    )
    error_message = "First boot and Proxy must install the same sampler, with a runtime directory kept between runs, before enabling its unprivileged timer."
  }
}

run "host_installs_the_party_export" {
  command = plan

  assert {
    condition = alltrue([
      for name, script in {
        "foundry-party.cjs"    = file("templates/foundry-party.cjs")
        "foundry-party-export" = replace(file("templates/foundry-party-export.py"), "@PARTY_BUCKET@", "foundry-party-793680745829")
      } :
      strcontains(local.user_data, "cat >/usr/local/sbin/${name} <<'${name == "foundry-party.cjs" ? "PARTY" : "PARTY_EXPORT"}'\n${script}") &&
      strcontains(local.user_data, "\nchmod 0755 /usr/local/sbin/${name}\n") &&
      strcontains(jsondecode(aws_ssm_document.proxy_setup.content).mainSteps[0].inputs.runCommand[0], "install_script /usr/local/sbin/${name} <<'${name == "foundry-party.cjs" ? "FOUNDRY_PARTY" : "FOUNDRY_PARTY_EXPORT"}'\n${script}")
    ])
    error_message = "First boot and Proxy must install the same party reader and export, with the party bucket's name filled in."
  }

  assert {
    condition     = strcontains(local.party_export_script, "\nBUCKET = 'foundry-party-793680745829'\n") && !strcontains(local.party_export_script, "@")
    error_message = "The installed export must name the party bucket."
  }
}

run "boot_certificate_renewal" {
  command = plan

  assert {
    condition = alltrue(flatten([
      for script in [
        local.user_data,
        jsondecode(aws_ssm_document.proxy_setup.content).mainSteps[0].inputs.runCommand[0],
        ] : [
        for expected in [
          "cert_boot_unit=/etc/systemd/system/foundry-cert-boot.service",
          "cat >\"$cert_boot_tmp\" <<UNIT\n[Unit]",
          "Wants=network-online.target time-sync.target",
          "After=network-online.target time-sync.target nginx.service",
          "Before=certbot-renew.service",
          "ConditionPathExists=$renewal_conf",
          "[Service]\nType=oneshot\nExecStart=/usr/bin/certbot renew --no-random-sleep-on-renew",
          "TimeoutStartSec=2min",
          "[Install]\nWantedBy=multi-user.target",
          "mv -f \"$cert_boot_tmp\" \"$cert_boot_unit\"",
          "systemctl daemon-reload\nsystemctl enable foundry-cert-boot.service",
        ] : strcontains(script, "\n${expected}\n")
      ]
    ]))
    error_message = "User data and Host control must enable a boot renewal that runs after nginx and before a missed timer run."
  }

  assert {
    condition = !can(regex(
      "(?m)^(After|Before|Requires|Requisite|Wants|BindsTo|PartOf|WantedBy|RequiredBy)=.*\\bfoundry(-cert-boot)?\\.service\\b",
      local.user_data,
    ))
    error_message = "Foundry must start independently of certificate renewal."
  }
}

# --- The Deploy workflow (ADR 0007) ---

# The deploy role never makes a role or changes who may assume one: the
# controllers and the Host control role come from infra/bootstrap, inside the
# boundary, and this root sets only their inline policies. The host's role and
# the snapshot role are left to Craig's admin profile.
run "the_root_makes_only_the_admin_roles" {
  command = plan

  assert {
    condition     = toset([for r in [aws_iam_role.host, aws_iam_role.host_dlm] : r.name]) == toset(["foundry-host", "foundry-dlm"])
    error_message = "The only roles this root makes are foundry-host and foundry-dlm, which only Craig's admin profile changes."
  }

  assert {
    condition = alltrue([
      for environment in ["dev", "prod"] :
      aws_lambda_function.controller[environment].role == "arn:aws:iam::793680745829:role/foundry-${environment}-controller"
    ])
    error_message = "Each controller runs as the role of its own name, which infra/bootstrap makes."
  }

  assert {
    condition     = aws_iam_role.host.permissions_boundary == null && aws_iam_role.host_dlm.permissions_boundary == null
    error_message = "The host and snapshot roles carry no boundary: the deploy role never changes them."
  }
}

# On a computer the plan runs as Craig's admin profile; the Deploy workflow's
# deploy.tfvars clears it, so the deploy role's credentials are used.
run "the_workflow_uses_the_environment_credentials" {
  command = plan

  variables {
    aws_profile = null
  }

  assert {
    condition     = var.aws_profile == null && can(regex("(?m)^aws_profile = null$", file("deploy.tfvars")))
    error_message = "deploy.tfvars must clear the profile, and the root must accept that."
  }
}

# --- The Lobby's controller ---

run "controller_names_carry_the_site_environment" {
  command = plan

  assert {
    condition = alltrue([
      for environment in ["dev", "prod"] : (
        aws_lambda_function.controller[environment].function_name == "foundry-${environment}-controller" &&
        aws_cloudwatch_log_group.controller[environment].name == "/aws/lambda/foundry-${environment}-controller" &&
        aws_cloudwatch_metric_alarm.controller_failing[environment].alarm_name == "foundry-${environment}-controller-failing"
      )
    ]) && length(aws_lambda_function.controller) == 2
    error_message = "There is one controller per Lobby site environment, dev and prod, named foundry-<env>-controller, because the site's boundary lets site-<env>-server call only *-<env>-*."
  }

  assert {
    condition = alltrue([
      for f in aws_lambda_function.controller : (
        f.runtime == "provided.al2023" &&
        f.architectures == tolist(["arm64"]) &&
        f.handler == "bootstrap" &&
        f.memory_size == 768 &&
        f.timeout == 10
      )
    ])
    error_message = "Both controllers must run the arm64 bootstrap on provided.al2023 with 768 MB of memory and a 10-second timeout."
  }

  assert {
    condition = alltrue([
      for environment in ["dev", "prod"] : (
        aws_cloudwatch_log_group.controller[environment].retention_in_days == 30 &&
        aws_lambda_function.controller[environment].logging_config[0].log_group == "/aws/lambda/foundry-${environment}-controller"
      )
    ])
    error_message = "Each controller logs to its own log group, kept 30 days (G8)."
  }
}

run "only_each_environments_site_role_may_call_its_controller" {
  command = plan

  assert {
    condition     = alltrue([for u in aws_lambda_function_url.controller : u.authorization_type == "AWS_IAM"])
    error_message = "Each Function URL must require a signed request."
  }

  assert {
    condition = alltrue([
      for environment in ["dev", "prod"] : (
        aws_lambda_permission.controller_site_url[environment].function_name == "foundry-${environment}-controller" &&
        aws_lambda_permission.controller_site_url[environment].principal == "arn:aws:iam::793680745829:role/site-${environment}-server" &&
        aws_lambda_permission.controller_site_url[environment].action == "lambda:InvokeFunctionUrl" &&
        aws_lambda_permission.controller_site_url[environment].function_url_auth_type == "AWS_IAM"
      )
    ]) && length(aws_lambda_permission.controller_site_url) == 2
    error_message = "lambda:InvokeFunctionUrl on each controller goes to that environment's site role alone."
  }

  assert {
    condition = alltrue([
      for environment in ["dev", "prod"] : (
        aws_lambda_permission.controller_site_invoke[environment].function_name == "foundry-${environment}-controller" &&
        aws_lambda_permission.controller_site_invoke[environment].principal == "arn:aws:iam::793680745829:role/site-${environment}-server" &&
        aws_lambda_permission.controller_site_invoke[environment].action == "lambda:InvokeFunction" &&
        aws_lambda_permission.controller_site_invoke[environment].invoked_via_function_url == true
      )
    ]) && length(aws_lambda_permission.controller_site_invoke) == 2
    error_message = "lambda:InvokeFunction on each controller goes to that environment's site role alone, and only through the URL."
  }
}

run "controller_role_is_least_privilege" {
  command = plan

  assert {
    condition = alltrue([
      for d in data.aws_iam_policy_document.controller :
      toset(flatten([for s in d.statement : tolist(s.actions)])) == toset([
        "logs:CreateLogStream",
        "logs:PutLogEvents",
        "ec2:DescribeInstances",
        "ssm:DescribeInstanceInformation",
        "ssm:GetCommandInvocation",
        "ec2:StartInstances",
        "ssm:SendCommand",
        "ec2:CreateTags",
        "s3:ListBucket",
        "s3:GetObject",
        "s3:PutObject",
      ]) && length(d.statement) == 8
    ])
    error_message = "The controller role grants exactly its log writes, the three reads, ec2:StartInstances, ssm:SendCommand, ec2:CreateTags and the party exports: no EC2 stop, no parameter reads, no command listing and no S3 delete."
  }

  assert {
    condition = alltrue([
      for d in data.aws_iam_policy_document.controller : (
        one([for s in d.statement : s if s.sid == "RecordStopOnHost"]).effect != "Deny" &&
        one([for s in d.statement : s if s.sid == "RecordStopOnHost"]).actions == toset(["ec2:CreateTags"]) &&
        one([for s in d.statement : s if s.sid == "RecordStopOnHost"]).resources == toset(["arn:aws:ec2:us-west-2:793680745829:instance/i-0123456789abcdef0"]) &&
        length(one([for s in d.statement : s if s.sid == "RecordStopOnHost"]).condition) == 2 &&
        anytrue([
          for c in one([for s in d.statement : s if s.sid == "RecordStopOnHost"]).condition :
          c.test == "ForAllValues:StringEquals" && c.variable == "aws:TagKeys" && toset(c.values) == toset(["foundry:stop-command", "foundry:stop-requested", "foundry:stop-by", "foundry:idle-since"])
        ]) &&
        anytrue([
          for c in one([for s in d.statement : s if s.sid == "RecordStopOnHost"]).condition :
          c.test == "Null" && c.variable == "aws:TagKeys" && toset(c.values) == toset(["false"])
        ])
      )
    ])
    error_message = "The controller may tag only the Foundry host, and only with the three stop tags and the idle timer."
  }

  assert {
    condition = alltrue([
      for d in data.aws_iam_policy_document.controller : jsonencode([
        for s in d.statement : {
          effect     = coalesce(s.effect, "Allow")
          actions    = sort(s.actions)
          resources  = sort(s.resources)
          conditions = [for c in s.condition : [c.test, c.variable, c.values]]
        } if anytrue([for a in s.actions : startswith(a, "s3:")])
        ]) == jsonencode([
        {
          effect     = "Allow"
          actions    = ["s3:ListBucket"]
          resources  = ["arn:aws:s3:::foundry-party-793680745829"]
          conditions = [["StringLike", "s3:prefix", ["exports/*"]]]
        },
        {
          effect     = "Allow"
          actions    = ["s3:GetObject"]
          resources  = ["arn:aws:s3:::foundry-party-793680745829/exports/*"]
          conditions = []
        },
        {
          effect     = "Allow"
          actions    = ["s3:PutObject"]
          resources  = ["arn:aws:s3:::foundry-party-793680745829/exports/small/*"]
          conditions = []
        },
      ])
    ])
    error_message = "Each controller may list and read only exports/ in the party bucket, and write only under exports/small/, never the current export."
  }

  assert {
    condition = alltrue([
      for d in data.aws_iam_policy_document.controller : (
        one([for s in d.statement : s if s.sid == "StartHost"]).actions == toset(["ec2:StartInstances"]) &&
        one([for s in d.statement : s if s.sid == "StartHost"]).resources == toset(["arn:aws:ec2:us-west-2:793680745829:instance/i-0123456789abcdef0"])
      )
    ])
    error_message = "The controller may start only the Foundry host."
  }

  assert {
    condition = alltrue([
      for d in data.aws_iam_policy_document.controller : (
        one([for s in d.statement : s if s.sid == "StopHost"]).actions == toset(["ssm:SendCommand"]) &&
        one([for s in d.statement : s if s.sid == "StopHost"]).resources == toset([
          "arn:aws:ec2:us-west-2:793680745829:instance/i-0123456789abcdef0",
          "arn:aws:ssm:us-west-2:793680745829:document/foundry-stop",
        ])
      )
    ])
    error_message = "The controller may send only the parameterless foundry-stop document, and only to the Foundry host: never foundry-shutdown alone or AWS-RunShellScript."
  }

  assert {
    condition = alltrue([
      for environment in ["dev", "prod"] : alltrue([
        for s in data.aws_iam_policy_document.controller[environment].statement :
        s.resources == toset(["arn:aws:logs:us-west-2:793680745829:log-group:/aws/lambda/foundry-${environment}-controller:*"])
        if anytrue([for a in s.actions : startswith(a, "logs:")])
      ])
    ])
    error_message = "Each controller may write only its own log group's streams."
  }

  assert {
    condition = alltrue(flatten([
      for d in data.aws_iam_policy_document.controller : [
        for s in d.statement :
        s.actions == toset(["ec2:DescribeInstances", "ssm:DescribeInstanceInformation", "ssm:GetCommandInvocation"]) if contains(tolist(s.resources), "*")
      ]
    ]))
    error_message = "Only the read actions, which have no resource-level permissions, may use a * resource."
  }

  assert {
    condition = alltrue([
      for environment in ["dev", "prod"] : (
        toset(aws_iam_role_policies_exclusive.controller[environment].policy_names) == toset(["foundry-${environment}-controller"]) &&
        length(aws_iam_role_policy_attachments_exclusive.controller[environment].policy_arns) == 0 &&
        aws_iam_role_policy.controller[environment].role == "foundry-${environment}-controller" &&
        aws_iam_role_policies_exclusive.controller[environment].role_name == "foundry-${environment}-controller"
      )
    ])
    error_message = "Each controller role keeps only its own inline policy and no managed policies."
  }
}

run "controller_watches_the_host" {
  command = plan

  assert {
    condition = alltrue([
      for environment in ["dev", "prod"] :
      aws_lambda_function.controller[environment].environment[0].variables == tomap({
        FOUNDRY_AWS_REGION    = "us-west-2"
        FOUNDRY_INSTANCE_ID   = "i-0123456789abcdef0"
        FOUNDRY_HTTPS_URL     = "https://foundry.craigdevjohnson.com/join"
        FOUNDRY_SITE_ROLE_ARN = "arn:aws:iam::793680745829:role/site-${environment}-server"
        FOUNDRY_PARTY_BUCKET  = "foundry-party-793680745829"
      })
    ])
    error_message = "The controller gets the Region, the host's instance ID, Foundry's /join page, its own environment's site role and the party bucket, and nothing else."
  }

  assert {
    condition     = alltrue([for f in aws_lambda_function.controller : f.environment[0].variables["FOUNDRY_INSTANCE_ID"] == aws_instance.host.id])
    error_message = "FOUNDRY_INSTANCE_ID must follow aws_instance.host, so a rebuild updates it."
  }

  assert {
    condition     = alltrue([for f in aws_lambda_function.controller : f.source_code_hash == filebase64sha256("tests/fixtures/bootstrap.zip")])
    error_message = "The function's hash comes from controller_package_path, so a new build redeploys it."
  }
}

run "controller_alarm_targets_workloads_alerts" {
  command = plan

  assert {
    condition = alltrue([
      for environment in ["dev", "prod"] : (
        aws_cloudwatch_metric_alarm.controller_failing[environment].namespace == "AWS/Lambda" &&
        aws_cloudwatch_metric_alarm.controller_failing[environment].metric_name == "Errors" &&
        aws_cloudwatch_metric_alarm.controller_failing[environment].dimensions["FunctionName"] == "foundry-${environment}-controller" &&
        aws_cloudwatch_metric_alarm.controller_failing[environment].statistic == "Sum" &&
        aws_cloudwatch_metric_alarm.controller_failing[environment].period == 300 &&
        aws_cloudwatch_metric_alarm.controller_failing[environment].evaluation_periods == 1 &&
        aws_cloudwatch_metric_alarm.controller_failing[environment].threshold == 1 &&
        aws_cloudwatch_metric_alarm.controller_failing[environment].comparison_operator == "GreaterThanOrEqualToThreshold" &&
        aws_cloudwatch_metric_alarm.controller_failing[environment].treat_missing_data == "notBreaching"
      )
    ])
    error_message = "Each controller's alarm fires on its first Lambda error in five minutes."
  }

  assert {
    condition = alltrue([
      for a in aws_cloudwatch_metric_alarm.controller_failing : (
        a.alarm_actions == toset(["arn:aws:sns:us-west-2:793680745829:alerts"]) &&
        a.ok_actions == toset(["arn:aws:sns:us-west-2:793680745829:alerts"])
      )
    ])
    error_message = "The controller alarms notify the workloads alerts topic, and clear there too."
  }
}

run "controller_outputs_are_keyed_by_site_environment" {
  command = plan

  assert {
    condition = (
      keys(output.controller_urls) == ["dev", "prod"] &&
      keys(output.controller_function_arns) == ["dev", "prod"]
    )
    error_message = "controller_urls and controller_function_arns are keyed by Lobby site environment."
  }

  # The mock gives invoke_arn and qualified_arn other values than arn, so an
  # output that takes the wrong attribute fails here.
  assert {
    condition = alltrue([
      for environment in ["dev", "prod"] : (
        output.controller_function_arns[environment] == aws_lambda_function.controller[environment].arn &&
        output.controller_urls[environment] == aws_lambda_function_url.controller[environment].function_url
      )
    ])
    error_message = "Each environment's outputs are that environment's function ARN (not invoke_arn or qualified_arn) and Function URL."
  }
}

run "controller_package_must_be_a_zip" {
  command = plan

  variables {
    # A file that exists, so only the validation fails.
    controller_package_path = "tests/foundry.tftest.hcl"
  }

  expect_failures = [var.controller_package_path]
}

run "stop_document_shuts_foundry_down_then_powers_off" {
  command = plan

  assert {
    condition = (
      aws_ssm_document.stop.name == "foundry-stop" &&
      aws_ssm_document.stop.document_type == "Command" &&
      !contains(keys(jsondecode(aws_ssm_document.stop.content)), "parameters")
    )
    error_message = "foundry-stop is a Command document with no parameters, so a caller can't change what runs."
  }

  assert {
    condition = (
      length(jsondecode(aws_ssm_document.stop.content).mainSteps) == 1 &&
      jsondecode(aws_ssm_document.stop.content).mainSteps[0].action == "aws:runShellScript" &&
      jsondecode(aws_ssm_document.stop.content).mainSteps[0].inputs.timeoutSeconds == "300" &&
      jsondecode(aws_ssm_document.stop.content).mainSteps[0].inputs.runCommand == [
        templatefile("templates/foundry-stop.sh.tftpl", {
          shutdown_script = file("templates/foundry-shutdown.sh")
          power_off       = file("templates/foundry-power-off.sh")
        })
      ]
    )
    error_message = "foundry-stop is one script built from the stop template, the shutdown script and the power-off."
  }

  assert {
    condition = (
      strcontains(
        jsondecode(aws_ssm_document.stop.content).mainSteps[0].inputs.runCommand[0],
        "if ! cat >\"$shutdown\" <<'FOUNDRY_SHUTDOWN_SCRIPT'\n${file("templates/foundry-shutdown.sh")}FOUNDRY_SHUTDOWN_SCRIPT\nthen\n  echo \"Could not write the shutdown script; leaving the host running\" >&2\n  exit 1\nfi\n\nif ! bash \"$shutdown\" 9>&-; then\n  echo \"The shutdown failed; leaving the host running\" >&2\n  exit 1\nfi\n"
      ) &&
      endswith(
        jsondecode(aws_ssm_document.stop.content).mainSteps[0].inputs.runCommand[0],
        "\nif ! (\n${file("templates/foundry-power-off.sh")}); then\n  rm -f \"$succeeded\"\n  exit 1\nfi\n"
      )
    )
    error_message = "foundry-stop must write the shutdown script whole to its own file, stop if that write fails, run it, and power off only if it exits 0."
  }

  # The dev and prod controllers can both send a stop at once.
  assert {
    condition = (
      strcontains(
        jsondecode(aws_ssm_document.stop.content).mainSteps[0].inputs.runCommand[0],
        "if ! flock -n 9; then\n  echo \"Another stop is shutting Foundry down; waiting for it\"\n"
      ) &&
      strcontains(
        jsondecode(aws_ssm_document.stop.content).mainSteps[0].inputs.runCommand[0],
        "if powering_off; then\n  echo \"Another stop shut Foundry down; the host powers off in a minute\"\n  exit 0\nfi\nif [[ \"$waited\" == true ]]; then\n  echo \"The other stop failed; leaving the host running\" >&2\n  exit 1\nfi\nif ! rm -f \"$succeeded\"; then\n"
      ) &&
      strcontains(
        jsondecode(aws_ssm_document.stop.content).mainSteps[0].inputs.runCommand[0],
        "  written=$(stat -c %Y \"$succeeded\" 2>/dev/null) || return 1\n  (($(date +%s) - written < 120))\n"
      ) &&
      endswith(
        jsondecode(aws_ssm_document.stop.content).mainSteps[0].inputs.runCommand[0],
        "\nif ! : >\"$succeeded\"; then\n  echo \"Could not record that Foundry shut down; leaving the host running\" >&2\n  exit 1\nfi\nif ! (\n${file("templates/foundry-power-off.sh")}); then\n  rm -f \"$succeeded\"\n  exit 1\nfi\n"
      )
    )
    error_message = "Only one foundry-stop runs the shutdown; one that waited for it, or arrives within two minutes of its success, ends as it did. The stop that ran it records its success before scheduling the power-off, and clears that record if the power-off can't be scheduled."
  }

  assert {
    condition = (
      strcontains(file("templates/foundry-power-off.sh"), "shutdown --poweroff +1") &&
      strcontains(one(jsondecode(aws_ssm_document.shutdown.content).mainSteps[0].inputs.runCommand), file("templates/foundry-shutdown.sh")) &&
      !strcontains(aws_ssm_document.shutdown.content, "shutdown --poweroff")
    )
    error_message = "The power-off waits a minute, and foundry-shutdown, which task host:stop runs, never powers the host off."
  }
}

# The dev and prod controllers act on the one host, so two schedules could send
# two stops.
run "only_the_prod_controller_runs_the_idle_check" {
  command = plan

  # The mock gives every rule one ARN.
  override_resource {
    target = aws_cloudwatch_event_rule.idle_stop
    values = {
      arn = "arn:aws:events:us-west-2:793680745829:rule/foundry-idle-stop"
    }
  }

  assert {
    condition = (
      aws_cloudwatch_event_rule.idle_stop.name == "foundry-idle-stop" &&
      aws_cloudwatch_event_rule.idle_stop.schedule_expression == "rate(5 minutes)" &&
      aws_cloudwatch_event_rule.idle_stop.event_pattern == null
    )
    error_message = "The idle check runs every five minutes and on no other event."
  }

  assert {
    condition = (
      aws_cloudwatch_event_target.idle_stop.rule == "foundry-idle-stop" &&
      aws_cloudwatch_event_target.idle_stop.arn == "arn:aws:lambda:us-west-2:793680745829:function:foundry-prod-controller"
    )
    error_message = "The schedule's target is the prod controller."
  }

  assert {
    condition = (
      aws_cloudwatch_event_target.idle_stop.input == "{\"foundry\":\"idle-check\"}" &&
      strcontains(file("../cmd/lambda/main.go"), "var idleCheckEvent = map[string]string{\"foundry\": \"idle-check\"}\n")
    )
    error_message = "The schedule must send exactly the input cmd/lambda takes for the idle check: the function answers any other event as a request."
  }

  assert {
    condition = (
      aws_lambda_permission.idle_stop.function_name == "foundry-prod-controller" &&
      aws_lambda_permission.idle_stop.action == "lambda:InvokeFunction" &&
      aws_lambda_permission.idle_stop.principal == "events.amazonaws.com" &&
      aws_lambda_permission.idle_stop.source_arn == "arn:aws:events:us-west-2:793680745829:rule/foundry-idle-stop"
    )
    error_message = "EventBridge may invoke only the prod controller, and only for the foundry-idle-stop rule."
  }
}

run "two_failed_idle_checks_alert" {
  command = plan

  assert {
    condition = (
      aws_cloudwatch_metric_alarm.idle_check_failed.alarm_name == "foundry-idle-check-failed" &&
      aws_cloudwatch_metric_alarm.idle_check_failed.namespace == "Foundry" &&
      aws_cloudwatch_metric_alarm.idle_check_failed.metric_name == "IdleCheckFailed" &&
      aws_cloudwatch_metric_alarm.idle_check_failed.dimensions == tomap({ FunctionName = "foundry-prod-controller" }) &&
      aws_cloudwatch_metric_alarm.idle_check_failed.statistic == "Sum" &&
      aws_cloudwatch_metric_alarm.idle_check_failed.period == 300 &&
      aws_cloudwatch_metric_alarm.idle_check_failed.evaluation_periods == 2 &&
      aws_cloudwatch_metric_alarm.idle_check_failed.threshold == 1 &&
      aws_cloudwatch_metric_alarm.idle_check_failed.comparison_operator == "GreaterThanOrEqualToThreshold" &&
      aws_cloudwatch_metric_alarm.idle_check_failed.treat_missing_data == "notBreaching"
    )
    error_message = "The alarm fires on two consecutive five-minute periods with a failed idle check, and a stopped host, which sends none, never fires it."
  }
}

# A tag the provider doesn't ignore is one the next apply removes.
run "a_plan_never_removes_the_tags_written_at_run_time" {
  command = plan

  assert {
    condition = (
      strcontains(file("providers.tf"), "keys = concat(local.controller_tag_keys, local.sampler_tag_keys)") &&
      toset(local.controller_tag_keys) == toset(["foundry:stop-command", "foundry:stop-requested", "foundry:stop-by", "foundry:idle-since"]) &&
      toset(local.sampler_tag_keys) == toset(["foundry:users", "foundry:world"])
    )
    error_message = "The provider must ignore every tag the controller and the host's sampler write on the host."
  }
}

run "a_failed_stop_alerts" {
  command = plan

  assert {
    condition = jsondecode(aws_cloudwatch_event_rule.stop_failed.event_pattern) == {
      source        = ["aws.ssm"]
      "detail-type" = ["EC2 Command Status-change Notification"]
      detail = {
        "document-name" = ["foundry-stop"]
        status          = ["Failed", "TimedOut", "Cancelled", "Canceled"]
      }
    }
    error_message = "A foundry-stop command that fails, times out or is cancelled must match the alert rule."
  }

  assert {
    condition     = aws_cloudwatch_event_target.stop_failed.arn == "arn:aws:sns:us-west-2:793680745829:alerts" && aws_cloudwatch_event_target.stop_failed.rule == "foundry-stop-failed"
    error_message = "The failed-stop rule notifies the workloads alerts topic."
  }
}
