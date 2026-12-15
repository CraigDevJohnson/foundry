provider "aws" {
  region     = "us-west-2"
  access_key = "dummy"
  secret_key = "dummy"

  skip_credentials_validation = true
  skip_metadata_api_check     = true
  skip_region_validation      = true
  skip_requesting_account_id  = true

  endpoints {
    iam = "http://127.0.0.1:1"
    sts = "http://127.0.0.1:1"
  }
}

override_data {
  target = data.aws_iam_openid_connect_provider.github
  values = {
    arn = "arn:aws:iam::793680745829:oidc-provider/token.actions.githubusercontent.com"
  }
}

override_data {
  target = data.aws_iam_roles.existing
  values = {
    names = []
    arns  = []
  }
}

override_resource {
  target = aws_iam_policy.boundary
  values = {
    arn = "arn:aws:iam::793680745829:policy/foundry-workload-boundary"
  }
}

override_resource {
  target = aws_iam_role.deployer
}

override_resource {
  target = aws_iam_role_policy.deployer
}

override_resource {
  target = aws_iam_role_policies_exclusive.deployer
}

override_resource {
  target = aws_iam_role_policy_attachments_exclusive.deployer
}

override_resource {
  target = aws_iam_role.controller
}

override_resource {
  target = aws_iam_role.host_control
}

run "policy_sizes" {
  # The deployer's policy includes the boundary ARN, which the override
  # supplies only at apply time.
  command = apply

  assert {
    condition     = length(replace(data.aws_iam_policy_document.deployer.json, "/\\s/", "")) <= 9900
    error_message = "The foundry-deployer inline policy has ${length(replace(data.aws_iam_policy_document.deployer.json, "/\\s/", ""))} non-whitespace characters. Keep it at or below 9,900."
  }

  assert {
    condition     = length(replace(data.aws_iam_policy_document.boundary.json, "/\\s/", "")) <= 6144
    error_message = "The foundry-workload-boundary policy has ${length(replace(data.aws_iam_policy_document.boundary.json, "/\\s/", ""))} non-whitespace characters. IAM allows at most 6,144."
  }
}
