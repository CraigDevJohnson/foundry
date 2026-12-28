# The role the Deploy workflow (.github/workflows/deploy.yml) applies the
# infra root as, and the permissions boundary on every role whose policy that
# root may change (ADR 0007).
#
# GitHub signs a short-lived OpenID Connect token for each job. AWS trusts that
# token through the account's GitHub provider, which aws-setup owns, and hands
# the deploy job temporary credentials, so no AWS key is stored in GitHub
# (aws-design §5.6, G2).

locals {
  # GitHub's immutable OIDC subject for this repository: it was created after
  # GitHub's 2026-07-15 cutover, so `sub` carries the owner and repository IDs
  # (owner@id/repo@id), which a transfer or rename keeps. The deploy role pins
  # it to the Deploy workflow's environment, which only main may deploy to,
  # and Craig approves every run in GitHub.
  github_repository  = "CraigDevJohnson@42454849/foundry@1361164956"
  deploy_environment = "deploy"

  account = local.workloads_account_id

  state_bucket_arn = "arn:aws:s3:::foundry-tofu-state-${local.account}"
  # The infra root's state and lock file only, not this root's.
  state_object_arns = [
    "${local.state_bucket_arn}/foundry/terraform.tfstate",
    "${local.state_bucket_arn}/foundry/terraform.tfstate.tflock",
  ]

  boundary_name = "foundry-workload-boundary"

  # The roles whose inline policies the deploy role may set, always inside
  # the boundary: the controllers and the Host control role, which roles.tf
  # makes. It never makes a role or changes who may assume one. The host's
  # role and the snapshot role carry policies the boundary doesn't cover, so
  # the deploy role may hand them to EC2 and Data Lifecycle Manager but never
  # change them.
  controller_role_arns = [
    for name in values(local.controller_role_names) : "arn:aws:iam::${local.account}:role/${name}"
  ]
  host_control_role_arn = "arn:aws:iam::${local.account}:role/${local.host_control_role_name}"
  bounded_roles         = concat(local.controller_role_arns, [local.host_control_role_arn])
  backup_snapshots      = "arn:aws:ec2:${local.region}::snapshot/*"
  foundry_roles         = "arn:aws:iam::${local.account}:role/foundry-*"

  functions = [
    "arn:aws:lambda:${local.region}:${local.account}:function:foundry-*-controller",
    "arn:aws:lambda:${local.region}:${local.account}:function:foundry-*-controller:*",
  ]
  # The Lobby's site roles, the only roles a controller may be opened to.
  site_role_arns = [
    "arn:aws:iam::${local.account}:role/site-dev-server",
    "arn:aws:iam::${local.account}:role/site-prod-server",
  ]
  log_groups = [
    "arn:aws:logs:${local.region}:${local.account}:log-group:/aws/lambda/foundry-*",
    "arn:aws:logs:${local.region}:${local.account}:log-group:/aws/lambda/foundry-*:*",
  ]
  alarms    = "arn:aws:cloudwatch:${local.region}:${local.account}:alarm:foundry-*"
  rules     = "arn:aws:events:${local.region}:${local.account}:rule/foundry-*"
  documents = "arn:aws:ssm:${local.region}:${local.account}:document/foundry-*"

  # The workloads alerts topic (aws-setup), the one place a Foundry alarm or
  # rule may notify.
  alerts_topic_arn = "arn:aws:sns:${local.region}:${local.account}:alerts"

  # The EC2 reads the provider makes for the infra root's resources in a
  # create, a refresh, an update, a host rebuild and a delete (recorded
  # against a local EC2 mock and checked against the provider's source).
  # None of them returns another workload's user data or secrets: the
  # instance read that can is granted only on Foundry's instances
  # (Ec2ReadFoundryInstances).
  ec2_read_actions = [
    "ec2:DescribeAddresses",
    "ec2:DescribeAddressesAttribute",
    "ec2:DescribeImages",
    "ec2:DescribeInstanceCreditSpecifications",
    "ec2:DescribeInstanceTypes",
    "ec2:DescribeInstances",
    "ec2:DescribeNetworkInterfaces",
    "ec2:DescribeRouteTables",
    "ec2:DescribeSecurityGroupRules",
    "ec2:DescribeSecurityGroups",
    "ec2:DescribeSubnets",
    "ec2:DescribeTags",
    "ec2:DescribeVolumes",
    "ec2:DescribeVpcAttribute",
    "ec2:DescribeVpcs",
  ]

  # The EC2 calls the infra root's resources make in a create, an update, a
  # host rebuild or a delete, besides reading and tagging.
  ec2_create_actions = [
    "ec2:AllocateAddress",
    "ec2:AuthorizeSecurityGroupEgress",
    "ec2:AuthorizeSecurityGroupIngress",
    "ec2:CreateSecurityGroup",
    "ec2:CreateVolume",
    "ec2:RunInstances",
  ]
  ec2_created_resources = [
    "arn:aws:ec2:${local.region}:${local.account}:elastic-ip/*",
    "arn:aws:ec2:${local.region}:${local.account}:instance/*",
    "arn:aws:ec2:${local.region}:${local.account}:security-group/*",
    "arn:aws:ec2:${local.region}:${local.account}:security-group-rule/*",
    "arn:aws:ec2:${local.region}:${local.account}:volume/*",
  ]
  ec2_change_actions = [
    "ec2:AssociateAddress",
    "ec2:AttachVolume",
    "ec2:DeleteSecurityGroup",
    "ec2:DeleteVolume",
    "ec2:DetachVolume",
    "ec2:DisassociateAddress",
    "ec2:ModifyInstanceAttribute",
    "ec2:ModifyInstanceMetadataOptions",
    "ec2:ModifySecurityGroupRules",
    "ec2:ModifyVolume",
    "ec2:ReleaseAddress",
    "ec2:RevokeSecurityGroupEgress",
    "ec2:RevokeSecurityGroupIngress",
    "ec2:StartInstances",
    "ec2:StopInstances",
    "ec2:TerminateInstances",
  ]

  # The EC2 resources the infra root manages carry project=foundry
  # (providers.tf's default tags). Changing or deleting one without it is
  # refused, so the deploy role can't touch another project's host.
  ec2_resources = [
    "arn:aws:ec2:${local.region}:${local.account}:instance/*",
    "arn:aws:ec2:${local.region}:${local.account}:volume/*",
    "arn:aws:ec2:${local.region}:${local.account}:security-group/*",
    "arn:aws:ec2:${local.region}:${local.account}:elastic-ip/*",
  ]

  # The controller keeps the latest stop and the idle timer on the host under
  # these tags (controller.tf).
  controller_tag_keys = ["foundry:stop-command", "foundry:stop-requested", "foundry:idle-since"]

  # The one controller that the idle check's schedule may invoke
  # (controller.tf, ADR 0009).
  idle_stop_function = "arn:aws:lambda:${local.region}:${local.account}:function:foundry-prod-controller"
}

data "aws_iam_openid_connect_provider" "github" {
  url = "https://token.actions.githubusercontent.com"
}

# ---------------------------------------------------------------------------
# The controllers and the Host control role share this boundary. Keep snapshot
# grants conditional on Host control, and party grants on the controllers, even
# if a future deploy broadens an inline policy.

data "aws_iam_policy_document" "boundary" {
  statement {
    sid       = "OwnLogs"
    actions   = ["logs:CreateLogStream", "logs:PutLogEvents"]
    resources = ["arn:aws:logs:${local.region}:${local.account}:log-group:/aws/lambda/foundry-*:*"]
  }

  # None of these has resource-level permissions.
  statement {
    sid = "ObserveHosts"
    actions = [
      "ec2:DescribeInstances",
      "ssm:DescribeInstanceInformation",
      "ssm:GetCommandInvocation",
    ]
    resources = ["*"]
  }

  statement {
    sid       = "ReadBackupPair"
    actions   = ["ec2:DescribeVolumes", "ec2:DescribeSnapshots"]
    resources = ["*"]

    condition {
      test     = "ArnEquals"
      variable = "aws:PrincipalArn"
      values   = [local.host_control_role_arn]
    }

    condition {
      test     = "StringEquals"
      variable = "aws:RequestedRegion"
      values   = [local.region]
    }
  }

  statement {
    sid     = "SnapshotFoundrySources"
    actions = ["ec2:CreateSnapshots"]
    resources = [
      "arn:aws:ec2:${local.region}:${local.account}:instance/*",
      "arn:aws:ec2:${local.region}:${local.account}:volume/*",
    ]

    condition {
      test     = "ArnEquals"
      variable = "aws:PrincipalArn"
      values   = [local.host_control_role_arn]
    }

    condition {
      test     = "StringEquals"
      variable = "aws:ResourceTag/project"
      values   = ["foundry"]
    }

    condition {
      test     = "StringEquals"
      variable = "aws:ResourceTag/Name"
      values   = ["foundry", "foundry-root", "foundry-data"]
    }
  }

  statement {
    sid       = "CreateBackupPair"
    actions   = ["ec2:CreateSnapshots"]
    resources = [local.backup_snapshots]

    condition {
      test     = "ArnEquals"
      variable = "aws:PrincipalArn"
      values   = [local.host_control_role_arn]
    }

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
      test     = "ArnEquals"
      variable = "aws:PrincipalArn"
      values   = [local.host_control_role_arn]
    }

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
    sid       = "StartAndStopFoundryHosts"
    actions   = ["ec2:StartInstances", "ec2:StopInstances"]
    resources = ["arn:aws:ec2:${local.region}:${local.account}:instance/*"]

    condition {
      test     = "StringEquals"
      variable = "aws:ResourceTag/project"
      values   = ["foundry"]
    }
  }

  # SendCommand needs both the instance and the document.
  statement {
    sid       = "CommandsToFoundryHosts"
    actions   = ["ssm:SendCommand"]
    resources = ["arn:aws:ec2:${local.region}:${local.account}:instance/*"]

    condition {
      test     = "StringEquals"
      variable = "ssm:resourceTag/project"
      values   = ["foundry"]
    }
  }

  statement {
    sid       = "FoundryDocumentsOnly"
    actions   = ["ssm:SendCommand"]
    resources = [local.documents]
  }

  statement {
    sid       = "RecordStopsOnFoundryHosts"
    actions   = ["ec2:CreateTags"]
    resources = ["arn:aws:ec2:${local.region}:${local.account}:instance/*"]

    condition {
      test     = "StringEquals"
      variable = "aws:ResourceTag/project"
      values   = ["foundry"]
    }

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

  # The party bucket (party.tf), as infra/controller.tf grants it.
  statement {
    sid       = "ListPartyExports"
    actions   = ["s3:ListBucket"]
    resources = [local.party_bucket_arn]

    condition {
      test     = "ArnEquals"
      variable = "aws:PrincipalArn"
      values   = local.controller_role_arns
    }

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

    condition {
      test     = "ArnEquals"
      variable = "aws:PrincipalArn"
      values   = local.controller_role_arns
    }
  }

  statement {
    sid       = "CacheSmallPortraits"
    actions   = ["s3:PutObject"]
    resources = ["${local.party_bucket_arn}/exports/small/*"]

    condition {
      test     = "ArnEquals"
      variable = "aws:PrincipalArn"
      values   = local.controller_role_arns
    }
  }
}

resource "aws_iam_policy" "boundary" {
  name        = local.boundary_name
  description = "Permissions boundary for the Foundry controllers and Host control role - Foundry hosts, documents and logs only"
  policy      = data.aws_iam_policy_document.boundary.json
}

# ---------------------------------------------------------------------------
# The deploy role. It trusts only the token of a job in this repository's
# deploy environment, with the exact aud and sub.

data "aws_iam_policy_document" "deployer_trust" {
  statement {
    actions = ["sts:AssumeRoleWithWebIdentity"]

    principals {
      type        = "Federated"
      identifiers = [data.aws_iam_openid_connect_provider.github.arn]
    }

    condition {
      test     = "StringEquals"
      variable = "token.actions.githubusercontent.com:aud"
      values   = ["sts.amazonaws.com"]
    }

    condition {
      test     = "StringEquals"
      variable = "token.actions.githubusercontent.com:sub"
      values   = ["repo:${local.github_repository}:environment:${local.deploy_environment}"]
    }
  }
}

resource "aws_iam_role" "deployer" {
  name                  = "foundry-deployer"
  description           = "GitHub Actions: plan and apply the foundry infra root from the deploy environment"
  assume_role_policy    = data.aws_iam_policy_document.deployer_trust.json
  max_session_duration  = 3600
  force_detach_policies = true
}

# Everything a plan and apply of the infra root needs. Each service is pinned
# to Foundry's names or tags wherever the action allows it. Fixed rules hold
# whatever a commit says: it never makes a role or changes who may assume
# one, and gives a role a policy only inside the boundary, which stays on; a Function URL is AWS_IAM only and a call is
# granted only to The Lobby's site roles, and on the prod controller to
# EventBridge; alarms notify only the alerts topic; a rule's targets are only
# that topic and the prod controller; and nothing reads a parameter or secret.
data "aws_iam_policy_document" "deployer" {
  # OpenTofu state: the infra root's key and lock file.
  statement {
    sid       = "StateList"
    actions   = ["s3:ListBucket"]
    resources = [local.state_bucket_arn]
  }

  statement {
    sid       = "StateReadWrite"
    actions   = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]
    resources = local.state_object_arns
  }

  # Reading the bucket's own settings, which state.tf manages. Changing them
  # stays with Craig's admin sign-in, so a deploy can't loosen who reaches
  # the state. On the bucket's ARN, s3:Get* matches only bucket-level reads:
  # an object read needs an object's ARN. The AWS provider (6.71.0) reads the
  # bucket's tags through S3 Control's ListTagsForResource, which s3:Get*
  # doesn't match.
  statement {
    sid       = "StateBucketSettingsRead"
    actions   = ["s3:Get*", "s3:ListTagsForResource"]
    resources = [local.state_bucket_arn]
  }

  # EC2: only the calls OpenTofu makes for the host, its data volume, Elastic
  # IP and security group (recorded from the provider's own requests), all in
  # us-west-2. Nothing else: no other kind of EC2 resource, no snapshot, image,
  # network or account setting.
  statement {
    sid       = "Ec2Read"
    actions   = local.ec2_read_actions
    resources = ["*"]

    condition {
      test     = "StringEquals"
      variable = "aws:RequestedRegion"
      values   = [local.region]
    }
  }

  # An instance's user data can hold another workload's secrets, so it is
  # read only from Foundry's instances.
  statement {
    sid       = "Ec2ReadFoundryInstances"
    actions   = ["ec2:DescribeInstanceAttribute"]
    resources = ["arn:aws:ec2:${local.region}:${local.account}:instance/*"]

    condition {
      test     = "StringEquals"
      variable = "aws:ResourceTag/project"
      values   = ["foundry"]
    }
  }

  # Each new instance, volume, security group, rule or Elastic IP carries
  # project=foundry from the start (providers.tf's default tags), or isn't
  # made.
  statement {
    sid       = "CreateOnlyTaggedFoundry"
    actions   = local.ec2_create_actions
    resources = local.ec2_created_resources

    condition {
      test     = "StringEquals"
      variable = "aws:RequestTag/project"
      values   = ["foundry"]
    }
  }

  # The rest of what a create names: the host's subnet, AMI and primary
  # network interface, and the VPC its security group goes in. EC2 checks no
  # tag on an interface here, so a launch could also name another workload's
  # unattached interface (ADR 0007).
  statement {
    sid     = "CreateInTheSharedNetwork"
    actions = ["ec2:CreateSecurityGroup", "ec2:RunInstances"]
    resources = [
      "arn:aws:ec2:${local.region}::image/*",
      "arn:aws:ec2:${local.region}:${local.account}:network-interface/*",
      "arn:aws:ec2:${local.region}:${local.account}:subnet/*",
      "arn:aws:ec2:${local.region}:${local.account}:vpc/*",
    ]
  }

  # A new host or rule may use only Foundry's security group.
  statement {
    sid       = "UseOnlyFoundrySecurityGroups"
    actions   = ["ec2:AuthorizeSecurityGroupEgress", "ec2:AuthorizeSecurityGroupIngress", "ec2:RunInstances"]
    resources = ["arn:aws:ec2:${local.region}:${local.account}:security-group/*"]

    condition {
      test     = "StringEquals"
      variable = "aws:ResourceTag/project"
      values   = ["foundry"]
    }
  }

  # Tagging a resource as it is made. ec2:CreateAction holds the API's bare
  # name, such as RunInstances, not the IAM action.
  statement {
    sid       = "TagOnCreate"
    actions   = ["ec2:CreateTags"]
    resources = ["arn:aws:ec2:${local.region}:${local.account}:*/*"]

    condition {
      test     = "StringEquals"
      variable = "ec2:CreateAction"
      values   = [for action in local.ec2_create_actions : trimprefix(action, "ec2:")]
    }
  }

  # Changing, retagging or deleting a resource, which the denies below allow
  # only when it carries project=foundry.
  statement {
    sid       = "ChangeFoundryEc2Resources"
    actions   = concat(local.ec2_change_actions, ["ec2:CreateTags", "ec2:DeleteTags"])
    resources = ["*"]

    condition {
      test     = "StringEquals"
      variable = "aws:RequestedRegion"
      values   = [local.region]
    }
  }

  statement {
    sid       = "OnlyFoundryEc2Resources"
    effect    = "Deny"
    actions   = concat(local.ec2_change_actions, ["ec2:AuthorizeSecurityGroupEgress", "ec2:AuthorizeSecurityGroupIngress"])
    resources = local.ec2_resources

    condition {
      test     = "StringNotEquals"
      variable = "aws:ResourceTag/project"
      values   = ["foundry"]
    }
  }

  # Outside a create, only a resource that already carries project=foundry
  # may be tagged, whatever kind it is.
  statement {
    sid       = "TagOnlyFoundryEc2Resources"
    effect    = "Deny"
    actions   = ["ec2:CreateTags", "ec2:DeleteTags"]
    resources = ["*"]

    condition {
      test     = "StringNotEquals"
      variable = "aws:ResourceTag/project"
      values   = ["foundry"]
    }

    condition {
      test     = "Null"
      variable = "ec2:CreateAction"
      values   = ["true"]
    }
  }

  # The project tag is set only when a resource is created, so another
  # project's resource can't be tagged into the rules above.
  statement {
    sid       = "ProjectTagOnlyAtCreation"
    effect    = "Deny"
    actions   = ["ec2:CreateTags", "ec2:DeleteTags"]
    resources = ["*"]

    condition {
      test     = "ForAnyValue:StringEquals"
      variable = "aws:TagKeys"
      values   = ["project"]
    }

    condition {
      test     = "Null"
      variable = "ec2:CreateAction"
      values   = ["true"]
    }
  }

  # Lambda: the controllers, their configuration and tags.
  statement {
    sid = "Controllers"
    actions = [
      "lambda:CreateFunction",
      "lambda:DeleteFunction",
      "lambda:DeleteFunctionUrlConfig",
      "lambda:Get*",
      "lambda:List*",
      "lambda:RemovePermission",
      "lambda:TagResource",
      "lambda:UntagResource",
      "lambda:UpdateFunctionCode",
      "lambda:UpdateFunctionConfiguration",
    ]
    resources = local.functions
  }

  # A create always names the auth type; an update names it only when it
  # changes it, and then it must still be AWS_IAM.
  statement {
    sid       = "FunctionUrlIamOnly"
    actions   = ["lambda:CreateFunctionUrlConfig", "lambda:UpdateFunctionUrlConfig"]
    resources = local.functions

    condition {
      test     = "StringEqualsIfExists"
      variable = "lambda:FunctionUrlAuthType"
      values   = ["AWS_IAM"]
    }
  }

  statement {
    sid       = "InvokeGrantsToTheSiteOnly"
    actions   = ["lambda:AddPermission"]
    resources = local.functions

    condition {
      test     = "StringEquals"
      variable = "lambda:Principal"
      values   = local.site_role_arns
    }
  }

  # The idle check's schedule. Lambda has no condition key that makes a grant
  # name the rule, so controller.tf names it and the plan test there checks it.
  statement {
    sid       = "InvokeGrantToEventBridge"
    actions   = ["lambda:AddPermission"]
    resources = [local.idle_stop_function]

    condition {
      test     = "StringEquals"
      variable = "lambda:Principal"
      values   = ["events.amazonaws.com"]
    }
  }

  # CloudWatch Logs: the controllers' log groups.
  statement {
    sid = "LogGroups"
    actions = [
      "logs:CreateLogGroup",
      "logs:DeleteLogGroup",
      "logs:DeleteRetentionPolicy",
      "logs:ListTagsForResource",
      "logs:PutRetentionPolicy",
      "logs:TagResource",
      "logs:UntagResource",
    ]
    resources = local.log_groups
  }

  # DescribeLogGroups takes no resource, and returns names and settings, never
  # log lines. Alarm settings hold no secrets, and are read on every alarm,
  # because a refused read would fail every plan.
  statement {
    sid       = "LogGroupAndAlarmRead"
    actions   = ["cloudwatch:DescribeAlarms", "logs:DescribeLogGroups"]
    resources = ["*"]
  }

  # Alarms named foundry-*, which may notify only the alerts topic.
  statement {
    sid       = "AlarmsNotifyOnlyAlerts"
    actions   = ["cloudwatch:PutMetricAlarm"]
    resources = [local.alarms]

    condition {
      test     = "ForAllValues:StringEquals"
      variable = "cloudwatch:AlarmActions"
      values   = [local.alerts_topic_arn]
    }
  }

  statement {
    sid = "Alarms"
    actions = [
      "cloudwatch:DeleteAlarms",
      "cloudwatch:ListTagsForResource",
      "cloudwatch:TagResource",
      "cloudwatch:UntagResource",
    ]
    resources = [local.alarms]
  }

  # The foundry-stop-failed rule, whose only target is the alerts topic, and
  # the foundry-idle-stop schedule, whose only target is the prod controller.
  statement {
    sid = "Rules"
    actions = [
      "events:DeleteRule",
      "events:DescribeRule",
      "events:DisableRule",
      "events:EnableRule",
      "events:ListTagsForResource",
      "events:ListTargetsByRule",
      "events:PutRule",
      "events:RemoveTargets",
      "events:TagResource",
      "events:UntagResource",
    ]
    resources = [local.rules]
  }

  # events:TargetArn holds every target in the request, so each must be the
  # alerts topic or the prod controller (ForAllValues), and a request must name
  # one (Null). One statement for both rules keeps the policy under its size
  # cap (tests/size.tftest.hcl).
  statement {
    sid       = "RuleTargets"
    actions   = ["events:PutTargets"]
    resources = [local.rules]

    condition {
      test     = "ForAllValues:ArnEquals"
      variable = "events:TargetArn"
      values   = [local.alerts_topic_arn, local.idle_stop_function]
    }

    condition {
      test     = "Null"
      variable = "events:TargetArn"
      values   = ["false"]
    }
  }

  # The foundry-shutdown and foundry-stop documents. Never their sharing, and
  # never sending one: only the Host control role and the controllers send.
  statement {
    sid = "Documents"
    actions = [
      "ssm:AddTagsToResource",
      "ssm:CreateDocument",
      "ssm:DeleteDocument",
      "ssm:DescribeDocument",
      "ssm:DescribeDocumentPermission",
      "ssm:GetDocument",
      "ssm:ListDocumentVersions",
      "ssm:ListTagsForResource",
      "ssm:RemoveTagsFromResource",
      "ssm:UpdateDocument",
      "ssm:UpdateDocumentDefaultVersion",
    ]
    resources = [local.documents]
  }

  # The snapshot policy is only read, so a plan can refresh it. A policy
  # snapshots every volume its target tags match and can share the snapshots
  # with other accounts, through foundry-dlm's service role, and DLM has no
  # condition key that limits either. So any change to it stays with Craig's
  # admin sign-in, like its role.
  statement {
    sid       = "SnapshotPolicyList"
    actions   = ["dlm:GetLifecyclePolicies"]
    resources = ["*"]
  }

  statement {
    sid = "SnapshotPolicyRead"
    actions = [
      "dlm:GetLifecyclePolicy",
      "dlm:ListTagsForResource",
    ]
    resources = ["arn:aws:dlm:${local.region}:${local.account}:policy/*"]

    condition {
      test     = "StringEquals"
      variable = "aws:ResourceTag/project"
      values   = ["foundry"]
    }
  }

  # IAM. The controllers' and the Host control role's inline policies are set
  # only while the role carries the boundary. Nothing else about a role: no
  # CreateRole, UpdateAssumeRolePolicy or DeleteRole (roles.tf), and no
  # managed policy.
  statement {
    sid = "RolesInsideBoundary"
    actions = [
      "iam:DeleteRolePolicy",
      "iam:DetachRolePolicy",
      "iam:PutRolePolicy",
    ]
    resources = local.bounded_roles

    condition {
      test     = "StringEquals"
      variable = "iam:PermissionsBoundary"
      values   = [aws_iam_policy.boundary.arn]
    }
  }

  statement {
    sid    = "BoundaryStays"
    effect = "Deny"
    actions = [
      "iam:DeleteRolePermissionsBoundary",
    ]
    resources = ["*"]
  }

  # It changes roles' policies but never becomes one, even a role whose trust
  # policy names it: a trust policy that names a role in the same account
  # needs no allow from that role's own policy.
  statement {
    sid       = "NeverAssumeRoles"
    effect    = "Deny"
    actions   = ["sts:AssumeRole*"]
    resources = ["*"]
  }

  # Reading Foundry's roles and the host's instance profile back.
  statement {
    sid = "ReadFoundryRoles"
    actions = [
      "iam:GetInstanceProfile",
      "iam:GetRole",
      "iam:GetRolePolicy",
      "iam:ListAttachedRolePolicies",
      "iam:ListInstanceProfileTags",
      "iam:ListInstanceProfilesForRole",
      "iam:ListRolePolicies",
      "iam:ListRoleTags",
    ]
    resources = [
      local.foundry_roles,
      "arn:aws:iam::${local.account}:instance-profile/foundry-*",
    ]
  }

  # Each role goes only to the service that uses it.
  statement {
    sid       = "PassControllerRolesToLambda"
    actions   = ["iam:PassRole"]
    resources = local.controller_role_arns

    condition {
      test     = "StringEquals"
      variable = "iam:PassedToService"
      values   = ["lambda.amazonaws.com"]
    }
  }

  statement {
    sid       = "PassHostRoleToEc2"
    actions   = ["iam:PassRole"]
    resources = ["arn:aws:iam::${local.account}:role/foundry-host"]

    condition {
      test     = "StringEquals"
      variable = "iam:PassedToService"
      values   = ["ec2.amazonaws.com"]
    }
  }
}

resource "aws_iam_role_policy" "deployer" {
  name   = "foundry-deployer"
  role   = aws_iam_role.deployer.id
  policy = data.aws_iam_policy_document.deployer.json
}

# Deletes any inline policy or managed attachment not listed here, so one added
# by hand shows up as drift (G7).
resource "aws_iam_role_policies_exclusive" "deployer" {
  role_name    = aws_iam_role.deployer.name
  policy_names = [aws_iam_role_policy.deployer.name]
}

resource "aws_iam_role_policy_attachments_exclusive" "deployer" {
  role_name   = aws_iam_role.deployer.name
  policy_arns = []
}
