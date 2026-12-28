# The controller (ADR 0003, ADR 0005, ADR 0006): the Go Lambda behind The
# Lobby's Foundry Tool. It answers the site's signed requests through a
# Function URL: it reads the host's state, starts the host, and sends it the
# foundry-stop document, which shuts Foundry down and powers the host off. One
# function per Lobby site environment, and only that environment's site role
# may call its URL (the-lobby ADR 0006). The prod function also runs the
# scheduled idle check (ADR 0009).

locals {
  # The Lobby's site environments. The site's permissions boundary lets
  # site-<env>-server invoke only Lambdas named *-<env>-*, so each environment
  # gets its own function with the environment in its name.
  site_environments = toset(["dev", "prod"])

  controller_names = {
    for environment in local.site_environments : environment => "foundry-${environment}-controller"
  }

  # Each function runs as the role of the same name, which infra/bootstrap
  # makes (ADR 0007): this root sets only its inline policy.
  controller_role_arns = {
    for environment, name in local.controller_names : environment => "arn:aws:iam::${local.workloads_account_id}:role/${name}"
  }

  # Built from the name rather than read from the log group, so the plan shows
  # the role's whole policy before anything is created.
  controller_log_group_names = {
    for environment, name in local.controller_names : environment => "/aws/lambda/${name}"
  }

  controller_site_role_arns = {
    for environment in local.site_environments :
    environment => "arn:aws:iam::${local.workloads_account_id}:role/site-${environment}-server"
  }

  # The page players open. The controller's HTTPS probe requires exactly
  # https://host[:port]/join and reports Foundry as responding only on a 200.
  foundry_join_url = "https://foundry.craigdevjohnson.com/join"

  # The stop runs the same clean shutdown as `task host:stop`, then powers the
  # host off, only if the shutdown exits 0.
  shutdown_script = file("${path.module}/templates/foundry-shutdown.sh")
  stop_script = templatefile("${path.module}/templates/foundry-stop.sh.tftpl", {
    shutdown_script = local.shutdown_script
    power_off       = file("${path.module}/templates/foundry-power-off.sh")
  })

  # Named here and built into an ARN, so the plan shows the role's whole
  # policy before the document exists.
  stop_document_name = "foundry-stop"
  stop_document_arn  = "arn:aws:ssm:${local.region}:${local.workloads_account_id}:document/${local.stop_document_name}"

  # The controller keeps the latest stop and the idle timer on the host under
  # these tags (internal/status). The provider ignores them, so a plan never
  # removes them.
  controller_tag_keys = ["foundry:stop-command", "foundry:stop-requested", "foundry:idle-since"]

  # The dev and prod controllers act on the same host, so only one runs the
  # idle check (ADR 0009).
  idle_stop_environment = "prod"
}

# infra/bootstrap makes the controllers' roles. An apply of this root from
# before the roles moved there would have made them here, so a state that
# holds them forgets them without deleting them, and the bootstrap adopts them.
removed {
  from = aws_iam_role.controller

  lifecycle {
    destroy = false
  }
}

# Sent by the controller when The Lobby or the idle check stops the host (ADR
# 0006, ADR 0009). It has no parameters, so SendCommand callers can't change
# what runs. A failure anywhere leaves the host running, and the
# foundry-stop-failed rule alerts.
resource "aws_ssm_document" "stop" {
  name            = local.stop_document_name
  document_type   = "Command"
  document_format = "JSON"

  content = jsonencode({
    schemaVersion = "2.2"
    description   = "Stop foundry.service and schedule power-off only after the checks and data flush succeed"
    mainSteps = [{
      action = "aws:runShellScript"
      name   = "stopFoundryAndHost"
      inputs = {
        timeoutSeconds = "300"
        runCommand     = [local.stop_script]
      }
    }]
  })

  lifecycle {
    precondition {
      # The stop script writes the shutdown script out through a heredoc.
      condition     = endswith(local.shutdown_script, "\n") && !can(regex("(?m)^FOUNDRY_SHUTDOWN_SCRIPT$", local.shutdown_script))
      error_message = "templates/foundry-shutdown.sh must end with a newline and never contain the line FOUNDRY_SHUTDOWN_SCRIPT: templates/foundry-stop.sh.tftpl ends its heredoc there."
    }
  }
}

resource "aws_cloudwatch_log_group" "controller" {
  for_each = local.site_environments

  name              = local.controller_log_group_names[each.key]
  retention_in_days = 30
}

# Least privilege (G7): the function writes its own log group, reads the
# host's state, starts the host, sends it the parameterless foundry-stop
# document, reads the party exports and keeps small portraits beside them. It
# can't stop the instance through EC2 or run anything else on the host.
data "aws_iam_policy_document" "controller" {
  for_each = local.site_environments

  statement {
    sid = "OwnLogsOnly"
    actions = [
      "logs:CreateLogStream",
      "logs:PutLogEvents",
    ]
    resources = ["arn:aws:logs:${local.region}:${local.workloads_account_id}:log-group:${local.controller_log_group_names[each.key]}:*"]
  }

  # None of these has resource-level permissions, so all need *. The
  # function asks only about the host in FOUNDRY_INSTANCE_ID, and reads only
  # the stop whose command ID it recorded on the host's tags. It never lists
  # commands: ssm:ListCommands would show every command sent in the account,
  # with its parameters.
  statement {
    sid = "ObserveHost"
    actions = [
      "ec2:DescribeInstances",
      "ssm:DescribeInstanceInformation",
      "ssm:GetCommandInvocation",
    ]
    resources = ["*"]
  }

  statement {
    sid       = "StartHost"
    actions   = ["ec2:StartInstances"]
    resources = [aws_instance.host.arn]
  }

  # SendCommand needs both the target instance and the document.
  statement {
    sid     = "StopHost"
    actions = ["ssm:SendCommand"]
    resources = [
      aws_instance.host.arn,
      local.stop_document_arn,
    ]
  }

  # The stop's command ID and time go on the host's own tags, so the status
  # can follow it with GetCommandInvocation, and so does the idle timer. Only
  # those three tags, and only on the host.
  statement {
    sid       = "RecordStopOnHost"
    actions   = ["ec2:CreateTags"]
    resources = [aws_instance.host.arn]

    condition {
      test     = "ForAllValues:StringEquals"
      variable = "aws:TagKeys"
      values   = local.controller_tag_keys
    }

    condition {
      test     = "Null"
      variable = "aws:TagKeys"
      values   = ["false"]
    }
  }

  # The party exports, which both controllers serve while the host is off. The
  # only thing a controller writes is a small copy of a portrait. The boundary
  # repeats these three grants (bootstrap/deployer.tf).
  statement {
    sid       = "ListPartyExports"
    actions   = ["s3:ListBucket"]
    resources = [local.party_bucket_arn]

    condition {
      test     = "StringLike"
      variable = "s3:prefix"
      values   = ["exports/*"]
    }
  }

  statement {
    sid       = "ReadPartyExports"
    actions   = ["s3:GetObject"]
    resources = ["${local.party_bucket_arn}/exports/*"]
  }

  statement {
    sid       = "CacheSmallPortraits"
    actions   = ["s3:PutObject"]
    resources = ["${local.party_bucket_arn}/exports/small/*"]
  }
}

resource "aws_iam_role_policy" "controller" {
  for_each = local.site_environments

  name   = local.controller_names[each.key]
  role   = local.controller_names[each.key]
  policy = data.aws_iam_policy_document.controller[each.key].json
}

# Deletes any inline policy or managed attachment not listed here, so one added
# by hand shows up as drift (G7).
resource "aws_iam_role_policies_exclusive" "controller" {
  for_each = local.site_environments

  role_name    = local.controller_names[each.key]
  policy_names = [aws_iam_role_policy.controller[each.key].name]
}

resource "aws_iam_role_policy_attachments_exclusive" "controller" {
  for_each = local.site_environments

  role_name   = local.controller_names[each.key]
  policy_arns = []
}

resource "aws_lambda_function" "controller" {
  for_each = local.site_environments

  function_name = local.controller_names[each.key]
  description   = "Foundry host status, start and stop for The Lobby ${each.key} site"
  role          = local.controller_role_arns[each.key]

  # `task build` writes the same zip for the same source, so an unchanged
  # build plans no change.
  filename         = var.controller_package_path
  source_code_hash = filebase64sha256(var.controller_package_path)
  handler          = "bootstrap"
  runtime          = "provided.al2023"
  architectures    = ["arm64"]

  memory_size = 256
  # Every route answers and every idle check ends within 6 seconds, and a sent
  # stop's record within 2 more; the site gives up at 7, so a longer run would
  # only cost money. A stop never waits for the host.
  timeout = 10

  environment {
    variables = {
      FOUNDRY_AWS_REGION = local.region
      # A rebuild changes the instance ID; the next apply updates it here.
      FOUNDRY_INSTANCE_ID = aws_instance.host.id
      FOUNDRY_HTTPS_URL   = local.foundry_join_url
      # Requests this role signed name the Member who asked for a start or
      # stop, which the function logs.
      FOUNDRY_SITE_ROLE_ARN = local.controller_site_role_arns[each.key]
      FOUNDRY_PARTY_BUCKET  = local.party_bucket
    }
  }

  logging_config {
    log_format = "Text"
    log_group  = aws_cloudwatch_log_group.controller[each.key].name
  }

  depends_on = [aws_iam_role_policy.controller]
}

resource "aws_lambda_function_url" "controller" {
  for_each = local.site_environments

  function_name      = aws_lambda_function.controller[each.key].function_name
  authorization_type = "AWS_IAM"
}

# The environment's site role is the only principal granted a call through this
# function's URL. The second statement is the lambda:InvokeFunction grant AWS also
# requires for a Function URL, limited to calls that come through the URL. AWS
# lets a principal in the same account call the URL on its own identity policy
# too, so the account's workload roles carrying no lambda:InvokeFunctionUrl
# (G7) is what keeps the site the only caller; the admin profile can call it,
# which the deploy check in README.md uses.
resource "aws_lambda_permission" "controller_site_url" {
  for_each = local.site_environments

  statement_id           = "AllowSiteThroughFunctionUrl"
  action                 = "lambda:InvokeFunctionUrl"
  function_name          = aws_lambda_function.controller[each.key].function_name
  principal              = local.controller_site_role_arns[each.key]
  function_url_auth_type = "AWS_IAM"
}

resource "aws_lambda_permission" "controller_site_invoke" {
  for_each = local.site_environments

  statement_id             = "AllowSiteInvokeThroughFunctionUrl"
  action                   = "lambda:InvokeFunction"
  function_name            = aws_lambda_function.controller[each.key].function_name
  principal                = local.controller_site_role_arns[each.key]
  invoked_via_function_url = true
}

# A crash, a timeout, or a start with invalid configuration (an init error).
# The function answers every other failure itself: a host it can't observe is
# reported as unknown, not as an error.
resource "aws_cloudwatch_metric_alarm" "controller_failing" {
  for_each = local.site_environments

  alarm_name          = "${local.controller_names[each.key]}-failing"
  alarm_description   = "The Foundry controller for The Lobby ${each.key} site crashed, timed out or could not start. See docs/operations.md."
  namespace           = "AWS/Lambda"
  metric_name         = "Errors"
  dimensions          = { FunctionName = aws_lambda_function.controller[each.key].function_name }
  statistic           = "Sum"
  period              = 300
  evaluation_periods  = 1
  threshold           = 1
  comparison_operator = "GreaterThanOrEqualToThreshold"
  treat_missing_data  = "notBreaching"

  alarm_actions = [local.alerts_topic_arn]
  ok_actions    = [local.alerts_topic_arn]
}

resource "aws_cloudwatch_metric_alarm" "controller_change_failed" {
  for_each = local.site_environments

  alarm_name          = "${local.controller_names[each.key]}-change-failed"
  alarm_description   = "The Foundry ${each.key} controller could not start the host, send a stop or record a sent stop. Check the change log before retrying."
  namespace           = "Foundry"
  metric_name         = "ChangeFailed"
  dimensions          = { FunctionName = aws_lambda_function.controller[each.key].function_name }
  statistic           = "Sum"
  period              = 300
  evaluation_periods  = 1
  threshold           = 1
  comparison_operator = "GreaterThanOrEqualToThreshold"
  treat_missing_data  = "notBreaching"

  actions_enabled = true
  alarm_actions   = [local.alerts_topic_arn]
  ok_actions      = [local.alerts_topic_arn]
}

# The idle check (ADR 0009): every five minutes, the prod controller looks once
# at the host and stops it after 60 minutes with nobody connected. The input is
# exactly what cmd/lambda takes for the check, and nothing sent to the Function
# URL can be that event. To pause the idle stop, disable this rule
# (docs/operations.md).
resource "aws_cloudwatch_event_rule" "idle_stop" {
  name                = "foundry-idle-stop"
  description         = "Check whether anyone uses Foundry, and stop its host after an hour with nobody connected. See docs/operations.md."
  schedule_expression = "rate(5 minutes)"
}

resource "aws_cloudwatch_event_target" "idle_stop" {
  rule      = aws_cloudwatch_event_rule.idle_stop.name
  target_id = "controller"
  # Built from the name, so the plan and its test show which controller it is.
  arn   = "arn:aws:lambda:${local.region}:${local.workloads_account_id}:function:${aws_lambda_function.controller[local.idle_stop_environment].function_name}"
  input = jsonencode({ foundry = "idle-check" })
}

# Only this rule, so no other rule, in this account or another, can invoke the
# controller.
resource "aws_lambda_permission" "idle_stop" {
  statement_id  = "AllowIdleStopSchedule"
  action        = "lambda:InvokeFunction"
  function_name = aws_lambda_function.controller[local.idle_stop_environment].function_name
  principal     = "events.amazonaws.com"
  source_arn    = aws_cloudwatch_event_rule.idle_stop.arn
}

# A check that can't tell whether anyone is connected, or can't save its timer,
# never leads to a stop, so two in a row mean that a forgotten host would keep
# running.
resource "aws_cloudwatch_metric_alarm" "idle_check_failed" {
  alarm_name          = "foundry-idle-check-failed"
  alarm_description   = "Two idle checks in a row could not tell whether anyone uses the Foundry host, or could not save its idle timer, so it will not stop by itself. See docs/operations.md."
  namespace           = "Foundry"
  metric_name         = "IdleCheckFailed"
  dimensions          = { FunctionName = aws_lambda_function.controller[local.idle_stop_environment].function_name }
  statistic           = "Sum"
  period              = 300
  evaluation_periods  = 2
  threshold           = 1
  comparison_operator = "GreaterThanOrEqualToThreshold"
  treat_missing_data  = "notBreaching"

  actions_enabled = true
  alarm_actions   = [local.alerts_topic_arn]
  ok_actions      = [local.alerts_topic_arn]
}

# A stop that fails, times out or is cancelled leaves the host running (ADR
# 0006), so Systems Manager's status event for it notifies the workloads
# us-west-2 alerts topic, whose policy lets EventBridge publish (aws-setup).
# The API spells a cancelled command "Cancelled" and the user guide
# "Canceled", and AWS doesn't say which the event carries, so both match.
resource "aws_cloudwatch_event_rule" "stop_failed" {
  name        = "foundry-stop-failed"
  description = "A Foundry stop from The Lobby or the idle check failed - the host is still running. See docs/operations.md."
  event_pattern = jsonencode({
    source        = ["aws.ssm"]
    "detail-type" = ["EC2 Command Status-change Notification"]
    detail = {
      "document-name" = [aws_ssm_document.stop.name]
      status          = ["Failed", "TimedOut", "Cancelled", "Canceled"]
    }
  })
}

resource "aws_cloudwatch_event_target" "stop_failed" {
  rule      = aws_cloudwatch_event_rule.stop_failed.name
  target_id = "alerts"
  arn       = local.alerts_topic_arn
}
