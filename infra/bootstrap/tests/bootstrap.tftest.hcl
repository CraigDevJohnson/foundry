# Offline plan checks of the deploy role and the boundary. The provider is
# mocked, so no AWS credentials or calls are needed: run
# `tofu -chdir=infra/bootstrap test` after `init -backend=false`.

mock_provider "aws" {
  mock_data "aws_iam_policy_document" {
    defaults = {
      json = "{\"Version\":\"2012-10-17\",\"Statement\":[]}"
    }
  }

  mock_data "aws_iam_openid_connect_provider" {
    defaults = {
      arn = "arn:aws:iam::793680745829:oidc-provider/token.actions.githubusercontent.com"
    }
  }

  # tofu test can't import, so no Foundry role exists here and the plan makes
  # all three rather than adopting them.
  mock_data "aws_iam_roles" {
    defaults = {
      names = []
      arns  = []
    }
  }

  mock_resource "aws_iam_policy" {
    defaults = {
      arn = "arn:aws:iam::793680745829:policy/foundry-workload-boundary"
    }
  }
}

run "deployer_trusts_only_the_deploy_environment" {
  command = plan

  assert {
    condition = jsonencode({
      for c in data.aws_iam_policy_document.deployer_trust.statement[0].condition : c.variable => [c.test, c.values]
      }) == jsonencode({
      "token.actions.githubusercontent.com:aud" = ["StringEquals", ["sts.amazonaws.com"]]
      "token.actions.githubusercontent.com:sub" = ["StringEquals", ["repo:CraigDevJohnson@42454849/foundry@1361164956:environment:deploy"]]
    })
    error_message = "The deploy role must require the STS audience and pin the immutable sub to the deploy environment."
  }

  assert {
    condition     = aws_iam_role.deployer.name == "foundry-deployer" && aws_iam_policy.boundary.name == "foundry-workload-boundary"
    error_message = "The infra root names the boundary and the README names the role: keep both names."
  }
}

# The deploy role never makes a role or changes who may assume one: IAM has
# no condition key on a trust policy, so a role it made could trust an outside
# account. It only sets the inline policies of the roles roles.tf makes, while
# they carry the boundary, which stays on. It can't reach itself and never
# becomes another role.
run "roles_change_only_inside_the_boundary" {
  command = plan

  assert {
    condition = toset(flatten([
      for s in data.aws_iam_policy_document.deployer.statement :
      [for a in s.actions : a if startswith(a, "iam:")] if s.effect != "Deny"
      ])) == toset([
      "iam:GetInstanceProfile", "iam:GetRole", "iam:GetRolePolicy", "iam:ListAttachedRolePolicies",
      "iam:ListInstanceProfileTags", "iam:ListInstanceProfilesForRole", "iam:ListRolePolicies", "iam:ListRoleTags",
      "iam:DeleteRolePolicy", "iam:DetachRolePolicy", "iam:PutRolePolicy", "iam:PassRole",
    ])
    error_message = "The deploy role may only read roles, set the bounded roles' inline policies and pass roles: no CreateRole, UpdateAssumeRolePolicy, DeleteRole, managed policy or boundary change."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.deployer.statement :
      length(setintersection(s.actions, toset(["iam:DeleteRolePolicy", "iam:DetachRolePolicy", "iam:PutRolePolicy"]))) == 0 || (
        s.sid == "RolesInsideBoundary" &&
        s.resources == toset([
          "arn:aws:iam::793680745829:role/foundry-dev-controller",
          "arn:aws:iam::793680745829:role/foundry-prod-controller",
          "arn:aws:iam::793680745829:role/foundry-host-control-ci",
        ]) &&
        anytrue([
          for c in s.condition : c.test == "StringEquals" && c.variable == "iam:PermissionsBoundary" &&
          toset(c.values) == toset(["arn:aws:iam::793680745829:policy/foundry-workload-boundary"])
        ])
      )
    ])
    error_message = "Only RolesInsideBoundary may change a role's policies, only on the two controllers and the Host control role, and only with the boundary on."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.deployer.statement :
      s.effect == "Deny" && contains(tolist(s.actions), "iam:DeleteRolePermissionsBoundary") && s.resources == toset(["*"])
    ])
    error_message = "The deploy role must never remove a role's boundary."
  }

  # A role it changes could name it in its trust policy; the deny keeps it
  # from becoming that role.
  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.deployer.statement :
      s.effect == "Deny" && contains(tolist(s.actions), "sts:AssumeRole*") && s.resources == toset(["*"])
    ])
    error_message = "The deploy role must never assume a role."
  }

  # Every IAM change is on the bounded roles, whose patterns don't match
  # foundry-deployer, foundry-host or foundry-dlm. Reads and PassRole aren't
  # changes.
  assert {
    condition = alltrue(flatten([
      for s in data.aws_iam_policy_document.deployer.statement : [
        for r in s.resources : alltrue([
          for name in ["foundry-deployer", "foundry-host", "foundry-dlm"] :
          !can(regex("^${replace(r, "*", ".*")}$", "arn:aws:iam::793680745829:role/${name}"))
        ])
        ] if s.effect != "Deny" && anytrue([
          for a in s.actions : startswith(a, "iam:") && !startswith(a, "iam:Get") && !startswith(a, "iam:List") && a != "iam:PassRole"
      ])
    ]))
    error_message = "No IAM change may reach the deploy role itself, the host's role or the snapshot role."
  }

  assert {
    condition = alltrue(flatten([
      for s in data.aws_iam_policy_document.deployer.statement : [
        for a in s.actions : !startswith(a, "iam:") || startswith(a, "iam:Get") || startswith(a, "iam:List") || a == "iam:PassRole" || s.sid == "RolesInsideBoundary"
      ] if s.effect != "Deny"
    ]))
    error_message = "IAM changes belong in RolesInsideBoundary, nowhere else."
  }
}

# Each role is handed only to the service that uses it.
run "roles_are_passed_only_to_their_service" {
  command = plan

  assert {
    condition = jsonencode(merge([
      for s in data.aws_iam_policy_document.deployer.statement : {
        for r in s.resources : r => [for c in s.condition : c.values if c.variable == "iam:PassedToService"][0]
      } if contains(tolist(s.actions), "iam:PassRole")
      ]...)) == jsonencode({
      "arn:aws:iam::793680745829:role/foundry-dev-controller"  = ["lambda.amazonaws.com"]
      "arn:aws:iam::793680745829:role/foundry-host"            = ["ec2.amazonaws.com"]
      "arn:aws:iam::793680745829:role/foundry-prod-controller" = ["lambda.amazonaws.com"]
    })
    error_message = "PassRole must name each role and the one service that uses it."
  }
}

# The controllers' execution roles and the Host control workflow's role are
# made here, inside the boundary, and trust only what uses them.
run "foundry_roles_are_made_here_inside_the_boundary" {
  command = plan

  assert {
    condition = alltrue([
      for role in concat([aws_iam_role.host_control], values(aws_iam_role.controller)) :
      role.permissions_boundary == "arn:aws:iam::793680745829:policy/foundry-workload-boundary"
    ]) && toset([for r in concat([aws_iam_role.host_control], values(aws_iam_role.controller)) : r.name]) == toset(["foundry-host-control-ci", "foundry-dev-controller", "foundry-prod-controller"])
    error_message = "foundry-dev-controller, foundry-prod-controller and foundry-host-control-ci must carry foundry-workload-boundary."
  }

  assert {
    condition = (
      length(data.aws_iam_policy_document.controller_trust.statement) == 1 &&
      data.aws_iam_policy_document.controller_trust.statement[0].actions == toset(["sts:AssumeRole"]) &&
      one(data.aws_iam_policy_document.controller_trust.statement[0].principals).type == "Service" &&
      one(data.aws_iam_policy_document.controller_trust.statement[0].principals).identifiers == toset(["lambda.amazonaws.com"])
    )
    error_message = "Only Lambda may assume a controller role."
  }

  assert {
    condition = (
      length(data.aws_iam_policy_document.host_control_trust.statement) == 1 &&
      data.aws_iam_policy_document.host_control_trust.statement[0].actions == toset(["sts:AssumeRoleWithWebIdentity"]) &&
      one(data.aws_iam_policy_document.host_control_trust.statement[0].principals).identifiers == toset(["arn:aws:iam::793680745829:oidc-provider/token.actions.githubusercontent.com"]) &&
      jsonencode({
        for c in data.aws_iam_policy_document.host_control_trust.statement[0].condition : c.variable => [c.test, c.values]
        }) == jsonencode({
        "token.actions.githubusercontent.com:aud" = ["StringEquals", ["sts.amazonaws.com"]]
        "token.actions.githubusercontent.com:sub" = ["StringEquals", ["repo:CraigDevJohnson@42454849/foundry@1361164956:environment:foundry-host"]]
      })
    )
    error_message = "The Host control role must trust only GitHub's tokens for this repository's foundry-host environment, with the STS audience."
  }
}

run "controllers_stay_private" {
  command = plan

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.deployer.statement :
      s.actions == toset(["lambda:CreateFunctionUrlConfig", "lambda:UpdateFunctionUrlConfig"]) &&
      anytrue([for c in s.condition : c.variable == "lambda:FunctionUrlAuthType" && toset(c.values) == toset(["AWS_IAM"])])
    ])
    error_message = "A Function URL may only be AWS_IAM."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.deployer.statement :
      !contains(tolist(s.actions), "lambda:AddPermission") || anytrue([
        for c in s.condition : c.test == "StringEquals" && c.variable == "lambda:Principal" &&
        toset(c.values) == toset(["arn:aws:iam::793680745829:role/site-dev-server", "arn:aws:iam::793680745829:role/site-prod-server"])
        ]) || (
        s.resources == toset(["arn:aws:lambda:us-west-2:793680745829:function:foundry-prod-controller"]) &&
        anytrue([
          for c in s.condition : c.test == "StringEquals" && c.variable == "lambda:Principal" &&
          toset(c.values) == toset(["events.amazonaws.com"])
        ])
      )
    ])
    error_message = "A controller may only be opened to The Lobby's site roles, and the prod controller to EventBridge for the idle check."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.deployer.statement :
      length(setintersection(s.actions, toset(["lambda:CreateFunctionUrlConfig", "lambda:UpdateFunctionUrlConfig", "lambda:AddPermission", "lambda:*"]))) == 0 ||
      contains(["FunctionUrlIamOnly", "InvokeGrantsToTheSiteOnly", "InvokeGrantToEventBridge"], s.sid)
    ])
    error_message = "No other statement may grant Function URL or invoke permission changes."
  }
}

run "alerts_go_only_to_the_alerts_topic" {
  command = plan

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.deployer.statement :
      !contains(tolist(s.actions), "cloudwatch:PutMetricAlarm") || anytrue([
        for c in s.condition : c.test == "ForAllValues:StringEquals" && c.variable == "cloudwatch:AlarmActions" &&
        toset(c.values) == toset(["arn:aws:sns:us-west-2:793680745829:alerts"])
      ])
    ])
    error_message = "An alarm may only notify the alerts topic."
  }

  # events:TargetArn lists every target in the request: a plain operator
  # would pass when any one of them is allowed.
  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.deployer.statement :
      !contains(tolist(s.actions), "events:PutTargets") || (
        anytrue([
          for c in s.condition : c.test == "ForAllValues:ArnEquals" && c.variable == "events:TargetArn" &&
          toset(c.values) == toset(["arn:aws:sns:us-west-2:793680745829:alerts", "arn:aws:lambda:us-west-2:793680745829:function:foundry-prod-controller"])
        ]) &&
        anytrue([
          for c in s.condition : c.test == "Null" && c.variable == "events:TargetArn" && toset(c.values) == toset(["false"])
        ])
      )
    ])
    error_message = "Every target a rule gets must be the alerts topic or the prod controller."
  }
}

# The deploy role reads and writes only the infra root's state, and never a
# parameter, secret or key.
run "no_state_or_secret_beyond_its_own" {
  command = plan

  assert {
    condition = one([
      for s in data.aws_iam_policy_document.deployer.statement : s.resources if contains(tolist(s.actions), "s3:PutObject")
      ]) == toset([
      "arn:aws:s3:::foundry-tofu-state-793680745829/foundry/terraform.tfstate",
      "arn:aws:s3:::foundry-tofu-state-793680745829/foundry/terraform.tfstate.tflock",
    ])
    error_message = "State writes must be the infra root's key and lock file only, never the bootstrap's."
  }

  assert {
    condition = alltrue(flatten([
      for s in data.aws_iam_policy_document.deployer.statement : [
        for a in s.actions : !can(regex("^(ssm:GetParameter|ssm:SendCommand|ssm:StartSession|ssm:ModifyDocumentPermission|secretsmanager:|kms:|sts:)", a))
      ] if s.effect != "Deny"
    ]))
    error_message = "The deploy role must never read a parameter, secret or key, run a command, open a session, share a document or assume another role."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.deployer.statement :
      !contains(tolist(s.actions), "s3:Get*") || s.resources == toset(["arn:aws:s3:::foundry-tofu-state-793680745829"])
    ])
    error_message = "s3:Get* must stay on the bucket's own ARN, where it reaches no object."
  }

  assert {
    condition = alltrue(flatten([
      for s in data.aws_iam_policy_document.deployer.statement : [
        for a in s.actions : !startswith(a, "s3:") || contains(["s3:ListBucket", "s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:Get*", "s3:ListTagsForResource"], a)
      ] if s.effect != "Deny"
    ]))
    error_message = "The deploy role must never change the state bucket's settings: that stays with Craig's admin sign-in."
  }
}

run "ec2_changes_stay_on_foundry_resources" {
  command = plan

  # Exactly the calls the provider makes for the host, its data volume,
  # Elastic IP and security group, besides reading.
  assert {
    condition = toset(flatten([
      for s in data.aws_iam_policy_document.deployer.statement :
      [for a in s.actions : a if startswith(a, "ec2:")] if s.effect != "Deny"
      ])) == toset([
      "ec2:DescribeAddresses", "ec2:DescribeAddressesAttribute", "ec2:DescribeImages",
      "ec2:DescribeInstanceAttribute", "ec2:DescribeInstanceCreditSpecifications", "ec2:DescribeInstanceTypes",
      "ec2:DescribeInstances", "ec2:DescribeNetworkInterfaces", "ec2:DescribeRouteTables",
      "ec2:DescribeSecurityGroupRules", "ec2:DescribeSecurityGroups", "ec2:DescribeSubnets", "ec2:DescribeTags",
      "ec2:DescribeVolumes", "ec2:DescribeVpcAttribute", "ec2:DescribeVpcs",
      "ec2:AllocateAddress", "ec2:AuthorizeSecurityGroupEgress", "ec2:AuthorizeSecurityGroupIngress",
      "ec2:CreateSecurityGroup", "ec2:CreateVolume", "ec2:RunInstances",
      "ec2:AssociateAddress", "ec2:AttachVolume", "ec2:DeleteSecurityGroup", "ec2:DeleteVolume",
      "ec2:DetachVolume", "ec2:DisassociateAddress", "ec2:ModifyInstanceAttribute",
      "ec2:ModifyInstanceMetadataOptions", "ec2:ModifySecurityGroupRules", "ec2:ModifyVolume", "ec2:ReleaseAddress",
      "ec2:RevokeSecurityGroupEgress", "ec2:RevokeSecurityGroupIngress", "ec2:StartInstances",
      "ec2:StopInstances", "ec2:TerminateInstances", "ec2:CreateTags", "ec2:DeleteTags",
    ])
    error_message = "The deploy role may make only the EC2 calls the infra root needs."
  }

  # An instance's user data can hold another workload's secrets: the read
  # that returns it is granted only on instances tagged project=foundry.
  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.deployer.statement :
      s.effect == "Deny" || !contains(s.actions, "ec2:DescribeInstanceAttribute") || (
        s.resources == toset(["arn:aws:ec2:us-west-2:793680745829:instance/*"]) &&
        anytrue([for c in s.condition : c.test == "StringEquals" && c.variable == "aws:ResourceTag/project" && toset(c.values) == toset(["foundry"])])
      )
    ])
    error_message = "User data may be read only from Foundry's instances."
  }

  # A new instance, volume, Elastic IP or rule is allowed only with
  # project=foundry in the request, and a new host or rule may use only a
  # security group that carries it.
  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.deployer.statement :
      s.effect == "Deny" ||
      length(setintersection(s.actions, toset(["ec2:AllocateAddress", "ec2:AuthorizeSecurityGroupEgress", "ec2:AuthorizeSecurityGroupIngress", "ec2:CreateSecurityGroup", "ec2:CreateVolume", "ec2:RunInstances"]))) == 0 ||
      anytrue([for c in s.condition : c.test == "StringEquals" && c.variable == "aws:RequestTag/project" && toset(c.values) == toset(["foundry"])]) ||
      (
        length(setintersection(s.resources, toset([
          "*",
          "arn:aws:ec2:us-west-2:793680745829:elastic-ip/*",
          "arn:aws:ec2:us-west-2:793680745829:instance/*",
          "arn:aws:ec2:us-west-2:793680745829:security-group-rule/*",
          "arn:aws:ec2:us-west-2:793680745829:volume/*",
        ]))) == 0 &&
        (
          !contains(tolist(s.resources), "arn:aws:ec2:us-west-2:793680745829:security-group/*") ||
          (
            !contains(tolist(s.actions), "ec2:CreateSecurityGroup") &&
            anytrue([for c in s.condition : c.test == "StringEquals" && c.variable == "aws:ResourceTag/project" && toset(c.values) == toset(["foundry"])])
          )
        )
      )
    ])
    error_message = "Every EC2 resource the deploy role creates must carry project=foundry in the request, and use only Foundry's security group."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.deployer.statement :
      s.sid == "OnlyFoundryEc2Resources" && s.effect == "Deny" &&
      length(setintersection(s.actions, toset(["ec2:TerminateInstances", "ec2:DeleteVolume", "ec2:DetachVolume", "ec2:ReleaseAddress", "ec2:DeleteSecurityGroup", "ec2:AssociateAddress", "ec2:AuthorizeSecurityGroupIngress"]))) == 7 &&
      anytrue([for c in s.condition : c.test == "StringNotEquals" && c.variable == "aws:ResourceTag/project" && toset(c.values) == toset(["foundry"])])
    ])
    error_message = "Destroying or changing an EC2 resource must need project=foundry."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.deployer.statement :
      s.sid == "TagOnlyFoundryEc2Resources" && s.effect == "Deny" && s.actions == toset(["ec2:CreateTags", "ec2:DeleteTags"]) && s.resources == toset(["*"]) &&
      anytrue([for c in s.condition : c.test == "StringNotEquals" && c.variable == "aws:ResourceTag/project" && toset(c.values) == toset(["foundry"])]) &&
      anytrue([for c in s.condition : c.test == "Null" && c.variable == "ec2:CreateAction" && toset(c.values) == toset(["true"])])
    ])
    error_message = "Outside a create, only a resource carrying project=foundry may be tagged."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.deployer.statement :
      s.sid == "ProjectTagOnlyAtCreation" && s.effect == "Deny" && s.actions == toset(["ec2:CreateTags", "ec2:DeleteTags"])
    ])
    error_message = "The project tag must only be set when a resource is created."
  }

  # EC2 sets ec2:CreateAction to the API's bare name, so a value with the
  # ec2: prefix never matches.
  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.deployer.statement :
      s.sid == "TagOnCreate" && s.actions == toset(["ec2:CreateTags"]) &&
      anytrue([
        for c in s.condition : c.test == "StringEquals" && c.variable == "ec2:CreateAction" &&
        toset(c.values) == toset(["AllocateAddress", "AuthorizeSecurityGroupEgress", "AuthorizeSecurityGroupIngress", "CreateSecurityGroup", "CreateVolume", "RunInstances"])
      ])
    ])
    error_message = "TagOnCreate must name each create by its bare API name, such as RunInstances."
  }

  # A grant on every resource holds only in us-west-2; the others name
  # us-west-2 in their ARNs.
  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.deployer.statement :
      s.effect == "Deny" || length([for a in s.actions : a if startswith(a, "ec2:")]) == 0 || (
        contains(tolist(s.resources), "*") ?
        anytrue([for c in s.condition : c.variable == "aws:RequestedRegion" && toset(c.values) == toset(["us-west-2"])]) :
        alltrue([for r in s.resources : startswith(r, "arn:aws:ec2:us-west-2:")])
      )
    ])
    error_message = "EC2 is granted in us-west-2 only."
  }
}

# The deploy role only reads the snapshot policy: a policy can snapshot any
# volume its tags match and share the snapshots, which no DLM condition
# limits, so every change to it is an admin apply.
run "snapshot_policy_is_read_only" {
  command = plan

  assert {
    condition = alltrue(flatten([
      for s in data.aws_iam_policy_document.deployer.statement : [
        for a in s.actions : !startswith(a, "dlm:") || contains(["dlm:GetLifecyclePolicies", "dlm:GetLifecyclePolicy", "dlm:ListTagsForResource"], a)
      ] if s.effect != "Deny"
    ]))
    error_message = "The deploy role may only read snapshot policies."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.deployer.statement :
      s.effect == "Deny" || !contains(tolist(s.actions), "iam:PassRole") ||
      !anytrue([for r in s.resources : can(regex("^${replace(r, "*", ".*")}$", "arn:aws:iam::793680745829:role/foundry-dlm"))])
    ])
    error_message = "The deploy role must not pass foundry-dlm: only a snapshot policy change would need it."
  }
}

# The boundary is the most the controllers and the Host control role can
# ever do, whatever inline policy a deploy gives them: Foundry's hosts,
# documents and logs, and never IAM, parameters, keys or other documents.
run "boundary_keeps_roles_to_foundry" {
  command = plan

  assert {
    condition = alltrue(flatten([
      for s in data.aws_iam_policy_document.boundary.statement : [
        for a in s.actions : contains([
          "logs:CreateLogStream", "logs:PutLogEvents",
          "ec2:DescribeInstances", "ssm:DescribeInstanceInformation", "ssm:GetCommandInvocation",
          "ec2:DescribeVolumes", "ec2:DescribeSnapshots", "ec2:CreateSnapshots",
          "ec2:StartInstances", "ec2:StopInstances", "ssm:SendCommand", "ec2:CreateTags",
          "s3:ListBucket", "s3:GetObject", "s3:PutObject",
        ], a)
      ]
    ]))
    error_message = "The boundary grants only the controllers' and the Host control role's actions."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.boundary.statement :
      !contains(s.resources, "*") ||
      s.actions == toset(["ec2:DescribeInstances", "ssm:DescribeInstanceInformation", "ssm:GetCommandInvocation"]) || (
        s.actions == toset(["ec2:DescribeVolumes", "ec2:DescribeSnapshots"]) &&
        anytrue([for c in s.condition : c.test == "StringEquals" && c.variable == "aws:RequestedRegion" && toset(c.values) == toset(["us-west-2"])])
      )
    ])
    error_message = "Only the reads without resource-level permissions may use a * resource."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.boundary.statement :
      length(setintersection(s.actions, toset(["ec2:StartInstances", "ec2:StopInstances", "ec2:CreateTags"]))) == 0 ||
      (s.actions == toset(["ec2:CreateTags"]) && s.resources == toset(["arn:aws:ec2:us-west-2::snapshot/*"])) ||
      anytrue([for c in s.condition : c.variable == "aws:ResourceTag/project" && toset(c.values) == toset(["foundry"])])
    ])
    error_message = "Starting, stopping and tagging need a host tagged project=foundry."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.boundary.statement :
      !contains(tolist(s.actions), "ssm:SendCommand") ||
      s.resources == toset(["arn:aws:ssm:us-west-2:793680745829:document/foundry-*"]) ||
      anytrue([for c in s.condition : c.variable == "ssm:resourceTag/project" && toset(c.values) == toset(["foundry"])])
    ])
    error_message = "SendCommand only of Foundry's documents to hosts tagged project=foundry, never AWS-RunShellScript."
  }

  assert {
    condition = one([
      for s in data.aws_iam_policy_document.boundary.statement : (
        s.effect != "Deny" && s.actions == toset(["ec2:CreateTags"]) &&
        s.resources == toset(["arn:aws:ec2:us-west-2:793680745829:instance/*"]) &&
        anytrue([for c in s.condition : c.test == "Null" && c.variable == "aws:TagKeys" && toset(c.values) == toset(["false"])]) &&
        anytrue([
          for c in s.condition : c.test == "ForAllValues:StringEquals" && c.variable == "aws:TagKeys" &&
          toset(c.values) == toset(["foundry:stop-command", "foundry:stop-requested", "foundry:stop-by", "foundry:idle-since"])
        ])
      ) if contains(s.actions, "ec2:CreateTags") && s.resources != toset(["arn:aws:ec2:us-west-2::snapshot/*"])
    ]) == true
    error_message = "The boundary must allow instance tagging for exactly the three stop tags and the idle timer."
  }
}

run "only_host_control_can_back_up_foundry" {
  command = plan

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.boundary.statement :
      anytrue([for c in s.condition : c.test == "ArnEquals" && c.variable == "aws:PrincipalArn" &&
        toset(c.values) == toset(["arn:aws:iam::793680745829:role/foundry-host-control-ci"])
      ])
      if length(setintersection(s.actions, toset(["ec2:DescribeVolumes", "ec2:DescribeSnapshots", "ec2:CreateSnapshots"]))) > 0 ||
      (contains(s.actions, "ec2:CreateTags") && contains(s.resources, "arn:aws:ec2:us-west-2::snapshot/*"))
    ])
    error_message = "Snapshot grants in the shared boundary must never extend to the controllers."
  }

  assert {
    condition = alltrue([
      for s in data.aws_iam_policy_document.boundary.statement :
      s.resources == toset(["arn:aws:ec2:us-west-2::snapshot/*"]) ?
      anytrue([for c in s.condition : c.test == "StringLike" && c.variable == "aws:RequestTag/foundry-request" && toset(c.values) == toset(["?*"])]) : (
        s.resources == toset(["arn:aws:ec2:us-west-2:793680745829:instance/*", "arn:aws:ec2:us-west-2:793680745829:volume/*"]) &&
        anytrue([for c in s.condition : c.test == "StringEquals" && c.variable == "aws:ResourceTag/project" && toset(c.values) == toset(["foundry"])]) &&
        anytrue([for c in s.condition : c.test == "StringEquals" && c.variable == "aws:ResourceTag/Name" && toset(c.values) == toset(["foundry", "foundry-root", "foundry-data"])])
      ) if contains(s.actions, "ec2:CreateSnapshots")
    ]) && length([for s in data.aws_iam_policy_document.boundary.statement : s if contains(s.actions, "ec2:CreateSnapshots")]) == 2
    error_message = "Only the tagged Foundry host and volumes can be sources. A new backup needs a request ID."
  }

  assert {
    condition = anytrue([
      for s in data.aws_iam_policy_document.boundary.statement :
      s.actions == toset(["ec2:DescribeVolumes", "ec2:DescribeSnapshots"]) && s.resources == toset(["*"])
      ]) && anytrue([
      for s in data.aws_iam_policy_document.boundary.statement :
      s.actions == toset(["ec2:CreateTags"]) && s.resources == toset(["arn:aws:ec2:us-west-2::snapshot/*"]) &&
      anytrue([for c in s.condition : c.test == "StringEquals" && c.variable == "ec2:CreateAction" && toset(c.values) == toset(["CreateSnapshots"])]) &&
      anytrue([for c in s.condition : c.test == "Null" && c.variable == "aws:TagKeys" && toset(c.values) == toset(["false"])]) &&
      anytrue([for c in s.condition : c.test == "ForAllValues:StringEquals" && c.variable == "aws:TagKeys" && toset(c.values) == toset(["Name", "project", "foundry-request"])])
    ])
    error_message = "Host control must be able to inspect backups and tag them only at creation with a nonempty list of permitted keys."
  }
}

# --- Party exports ---

run "party_bucket_is_private" {
  command = plan

  assert {
    condition     = aws_s3_bucket.party.bucket == "foundry-party-793680745829" && !coalesce(aws_s3_bucket.party.force_destroy, false)
    error_message = "The party bucket keeps its name, which the infra root repeats, and is never emptied by a destroy."
  }

  assert {
    condition = (
      aws_s3_bucket_public_access_block.party.bucket == "foundry-party-793680745829" &&
      aws_s3_bucket_public_access_block.party.block_public_acls &&
      aws_s3_bucket_public_access_block.party.block_public_policy &&
      aws_s3_bucket_public_access_block.party.ignore_public_acls &&
      aws_s3_bucket_public_access_block.party.restrict_public_buckets
    )
    error_message = "All four public access blocks must be on."
  }

  assert {
    condition = (
      aws_s3_bucket_ownership_controls.party.bucket == "foundry-party-793680745829" &&
      one(aws_s3_bucket_ownership_controls.party.rule).object_ownership == "BucketOwnerEnforced"
    )
    error_message = "The bucket owner must own every object, with ACLs off."
  }

  assert {
    condition = (
      aws_s3_bucket_server_side_encryption_configuration.party.bucket == "foundry-party-793680745829" &&
      one(one(aws_s3_bucket_server_side_encryption_configuration.party.rule).apply_server_side_encryption_by_default).sse_algorithm == "AES256"
    )
    error_message = "The bucket must encrypt with SSE-S3."
  }

  assert {
    condition = jsonencode([
      for s in data.aws_iam_policy_document.party_tls_only.statement : {
        effect     = s.effect
        actions    = sort(s.actions)
        resources  = sort(s.resources)
        principals = [for p in s.principals : [p.type, p.identifiers]]
        conditions = [for c in s.condition : [c.test, c.variable, c.values]]
      }
      ]) == jsonencode([{
        effect     = "Deny"
        actions    = ["s3:*"]
        resources  = ["arn:aws:s3:::foundry-party-793680745829", "arn:aws:s3:::foundry-party-793680745829/*"]
        principals = [["*", ["*"]]]
        conditions = [["Bool", "aws:SecureTransport", ["false"]]]
    }]) && aws_s3_bucket_policy.party.bucket == "foundry-party-793680745829"
    error_message = "The bucket policy must only deny every request without TLS. It grants nobody access."
  }
}

run "party_lifecycle_keeps_current_exports" {
  command = plan

  assert {
    condition = jsonencode([
      for r in aws_s3_bucket_lifecycle_configuration.party.rule : {
        status = r.status
        prefix = one(r.filter).prefix
        abort  = [for a in r.abort_incomplete_multipart_upload : a.days_after_initiation]
        expire = [for e in r.expiration : e.days]
      }
      ]) == jsonencode([
      { status = "Enabled", prefix = "exports/", abort = [7], expire = [] },
      { status = "Enabled", prefix = "exports/small/", abort = [], expire = [7] },
    ])
    error_message = "Incomplete uploads end after 7 days and only small portraits expire: a current export never does."
  }
}

# Host control shares this boundary, so each party grant names the controllers.
run "only_controllers_reach_party_exports" {
  command = plan

  assert {
    condition = jsonencode([
      for s in data.aws_iam_policy_document.boundary.statement : {
        effect     = coalesce(s.effect, "Allow")
        actions    = sort(s.actions)
        resources  = sort(s.resources)
        conditions = { for c in s.condition : c.variable => [c.test, sort(c.values)] }
      } if anytrue([for a in s.actions : startswith(a, "s3:")])
      ]) == jsonencode([
      {
        effect    = "Allow"
        actions   = ["s3:ListBucket"]
        resources = ["arn:aws:s3:::foundry-party-793680745829"]
        conditions = {
          "aws:PrincipalArn" = ["ArnEquals", ["arn:aws:iam::793680745829:role/foundry-dev-controller", "arn:aws:iam::793680745829:role/foundry-prod-controller"]]
          "s3:prefix"        = ["StringLike", ["exports/*"]]
        }
      },
      {
        effect    = "Allow"
        actions   = ["s3:GetObject"]
        resources = ["arn:aws:s3:::foundry-party-793680745829/exports/*"]
        conditions = {
          "aws:PrincipalArn" = ["ArnEquals", ["arn:aws:iam::793680745829:role/foundry-dev-controller", "arn:aws:iam::793680745829:role/foundry-prod-controller"]]
        }
      },
      {
        effect    = "Allow"
        actions   = ["s3:PutObject"]
        resources = ["arn:aws:s3:::foundry-party-793680745829/exports/small/*"]
        conditions = {
          "aws:PrincipalArn" = ["ArnEquals", ["arn:aws:iam::793680745829:role/foundry-dev-controller", "arn:aws:iam::793680745829:role/foundry-prod-controller"]]
        }
      },
    ])
    error_message = "The boundary lets only the two controllers list and read exports/ and write exports/small/. Host control gets no S3 access."
  }

  assert {
    condition = alltrue(flatten([
      for s in data.aws_iam_policy_document.deployer.statement : [
        for r in s.resources : startswith(r, "arn:aws:s3:::foundry-tofu-state-793680745829")
      ] if s.effect != "Deny" && anytrue([for a in s.actions : startswith(a, "s3:") || startswith(a, "*")])
    ]))
    error_message = "The deploy role must have no access to the party bucket."
  }
}
