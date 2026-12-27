output "deployer_role_arn" {
  description = "The role the Deploy workflow assumes."
  value       = aws_iam_role.deployer.arn
}

output "boundary_arn" {
  description = "The permissions boundary the controllers and the Host control role carry."
  value       = aws_iam_policy.boundary.arn
}

output "host_control_role_arn" {
  description = "The role the Host control workflow assumes."
  value       = aws_iam_role.host_control.arn
}
