# Contents

* [Functions](#functions)
  * [Azure ASG](#case-conversion)
    * [icase_asgid](#icase_asgid)

# Functions

## Case conversion

### icase_asgid

`icase_asgid(uppercase bool, input string) string`

Generate Azure ASG id with upper or lower case resource group and ASG name

Example:

```hcl

locals {
  input = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-name/providers/Microsoft.Network/applicationSecurityGroups/asg-name"
}

output "asgid" {
  value = provider::saasutils::icase_asgid(false, local.input)
}

output "asgid-with-case" {
  value = provider::saasutils::icase_asgid(true, local.input)
}

# asgid = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-name/providers/Microsoft.Network/applicationSecurityGroups/asg-name"
# asgid-with-case = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/RG-NAME/providers/Microsoft.Network/applicationSecurityGroups/ASG-NAME"
```

# Command line actions

## Generating documentation

```
go generate ./...
```

## Linting

```
golangci-lint run
```

## Running tests

```
go test -v terraform-provider-saasutils/internal/provider
```

### Confluence integration tests

`TestIntegrationConfluencePage_*` run against a real Confluence Cloud site: they create, update and
trash child pages of a test page. They are skipped unless `TF_ACC` and the variables below are set.

```
CONFLUENCE_SITE=saas-office.atlassian.net \
CONFLUENCE_USER=<atlassian account email> \
CONFLUENCE_TOKEN_FILE=~/.confluence-key \
CONFLUENCE_SPACE=platform \
CONFLUENCE_PARENT=1226309633 \
make testint
```

`CONFLUENCE_TOKEN` can replace `CONFLUENCE_TOKEN_FILE`. Page 1226309633 is
[Tests terraform-provider-saasutils](https://saas-office.atlassian.net/wiki/spaces/platform/pages/1226309633).

## Running an example

```
cd examples/functions/icase_asgid
terraform init
terraform plan

Changes to Outputs:
  + asgid = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/rg-name/providers/Microsoft.Network/applicationSecurityGroups/asg-name"
  + asgid-with-case = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/RG-NAME/providers/Microsoft.Network/applicationSecurityGroups/ASG-NAME"
```

## Running CKbox example to get allowed files extensions 

```
# These two can be found in data-plane via `tofu state show -show-sensitive 'module.customer["rec"].saasutils_ckbox_access_key.customer-ckbox-access-key'`
read -s envid
read -s accesskey
cd examples/functions/jwt_signed
tofu init
tofu apply -var "environment_id=$envid' -var "access_key=$accesskey"
```

This will output the JSON list of extensions allowed for upload in CKbox

## Building for macOS (Apple Silicon)

```powershell
$env:GOOS = "darwin"; $env:GOARCH = "arm64"; go build -o terraform-provider-saasutils_darwin_arm64
```

## Building for Linux (x86_64)

```bash
GOOS=linux GOARCH=amd64 go build -o terraform-provider-saasutils_linux_amd64
```

## Building for Windows (x86_64)

```bash
GOOS=windows GOARCH=amd64 go build -o terraform-provider-saasutils_windows_amd64.exe
```
