# Live service verification

Use the [registered operations workflow](../deploy/tencent/README.md#6-operations) for the shared host. The `providers` check reads the active production slot and consumes provider tokens using synthetic Health and Journal requests. The root `.env.production` can belong to a retired account.

The checker generates its own image and object identifiers, uses the same upload authorization and model clients as the gateway, verifies byte-for-byte retrieval, rejects anonymous object access, and deletes its temporary object. It does not create App Attest identities, subscriptions, user records, or free quota in production. Output contains pass/fail results without object URLs, keys, prompts, or model responses.

A successful result verifies storage and provider connectivity. App consent, authentication, purchase, entitlement synchronization, and user confirmation require separate journey acceptance. Public HTTPS and Apple server callbacks are separate release gates.
