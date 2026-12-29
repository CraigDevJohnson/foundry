plugin "aws" {
  enabled = true
  version = "0.50.0"
  source  = "github.com/terraform-linters/tflint-ruleset-aws"
}

# Both roots constrain OpenTofu in language.compatible_with instead.
rule "terraform_required_version" {
  enabled = false
}
