# The private bucket for party exports (issue #115). The host writes the
# current export, and both controllers read it while the host is off. It is
# made here, with Craig's admin sign-in, so the deploy role never gets a grant
# on it.

locals {
  party_bucket     = "foundry-party-${local.account}"
  party_bucket_arn = "arn:aws:s3:::${local.party_bucket}"
}

# Never versioned: a replaced or removed export must not stay readable.
resource "aws_s3_bucket" "party" {
  bucket = local.party_bucket

  lifecycle {
    prevent_destroy = true
  }
}

resource "aws_s3_bucket_public_access_block" "party" {
  bucket = aws_s3_bucket.party.bucket

  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_ownership_controls" "party" {
  bucket = aws_s3_bucket.party.bucket

  rule {
    object_ownership = "BucketOwnerEnforced"
  }
}

resource "aws_s3_bucket_server_side_encryption_configuration" "party" {
  bucket = aws_s3_bucket.party.bucket

  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm = "AES256"
    }
  }
}

# exports/current/ has no expiry: a world keeps its export until the host
# replaces it or an operator removes it. The controllers can make the small
# portraits again from the current export.
resource "aws_s3_bucket_lifecycle_configuration" "party" {
  bucket = aws_s3_bucket.party.bucket

  rule {
    id     = "abort-incomplete-uploads"
    status = "Enabled"

    filter {
      prefix = "exports/"
    }

    abort_incomplete_multipart_upload {
      days_after_initiation = 7
    }
  }

  rule {
    id     = "expire-small-portraits"
    status = "Enabled"

    filter {
      prefix = "exports/small/"
    }

    expiration {
      days = 7
    }
  }
}

data "aws_iam_policy_document" "party_tls_only" {
  statement {
    sid     = "DenyInsecureTransport"
    effect  = "Deny"
    actions = ["s3:*"]
    resources = [
      local.party_bucket_arn,
      "${local.party_bucket_arn}/*",
    ]

    principals {
      type        = "*"
      identifiers = ["*"]
    }

    condition {
      test     = "Bool"
      variable = "aws:SecureTransport"
      values   = ["false"]
    }
  }
}

resource "aws_s3_bucket_policy" "party" {
  bucket = aws_s3_bucket.party.bucket
  policy = data.aws_iam_policy_document.party_tls_only.json

  # Avoid concurrent bucket-level S3 calls on the same bucket.
  depends_on = [aws_s3_bucket_public_access_block.party]
}
