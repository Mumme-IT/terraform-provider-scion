# Hub endpoint binding

`scion_template` and `scion_harness_config` record the verified Hub API endpoint
when Terraform creates or imports an object. Read, update, and delete require
that same endpoint, even during apply with a saved plan or with refresh disabled.
Rotating the token does not change the endpoint binding.

## Recover state that predates the binding

1. Verify the original Hub endpoint and the object's scoped ID. Configure the
   provider to use that endpoint. Do not recover against a different Hub, even
   if it has an object with the same scope and UUID.
2. Back up the state. Run `terraform state rm ADDRESS`. This step removes the
   Terraform binding without deleting the catalog object.
3. Run `terraform import ADDRESS SCOPED_ID` before applying any changes. Import
   verifies the object at the configured Hub and binds the state to that endpoint.
4. If Terraform previously managed the manifest, explicitly re-establish content
   ownership with `content_takeover_hash` before applying. Import records
   metadata only.

Use `global/UUID`, `project/PROJECT_UUID/UUID`, or `user/USER_UUID/UUID` for
`SCOPED_ID`.
