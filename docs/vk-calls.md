# VK Calls and migration from v0.7.0-beta

The [v0.7.0-beta integration](https://github.com/romanrublev/turnrelay/tree/v0.7.0-beta/provider/vk)
combined joining a call and selecting a relay. In Core v1 the application
owns the credential source. A call link alone cannot start a Core session.

Core v1.2.0 adds `provider/ice` to select relay URLs from credentials
already issued to the host. Set `provider.Credential.ExpiresAt` to enable
[automatic renewal](providers.md#during-a-session). The host must provide
a callback that can obtain a fresh credential from an authorized issuer.

| Earlier code | Behavior | Current approach |
| --- | --- | --- |
| `link.go`, `vkcalls.go`, `client.go` | Derived an ID from a call link and depended on anonymous client login flows. | A short local source ID selects a host-approved callback. The host controls authentication. |
| `captcha*.go`, `resolver.go` | Included service-specific challenge handling and DNS policy. | Keep these outside Core. Propagate cancellation and rate limits to the caller. |
| `client.go` function `turnCredFromJoin` | Read username, credential and URLs from `turn_server`. Dropped TCP entries and stripped the scheme from the remaining addresses. | [Select the matching ICE URLs](providers.md#adapt-an-existing-webrtc-issuer) and enforce their transport before dialing. |
| Returned credential | Included the fetch time without an issuer expiry. | Obtain an explicit expiry from the issuer. Renew in the existing application session. |

## What the public API confirms

The [public calls methods in VK API schema 5.199](https://github.com/VKCOM/vk-api-schema/blob/master/calls/methods.json)
describe starting and finishing a call. The [start response](https://github.com/VKCOM/vk-api-schema/blob/master/calls/responses.json)
contains join links and optional [short call credentials](https://github.com/VKCOM/vk-api-schema/blob/master/calls/objects.json).
This schema does not document a TURN credential issuer for third-party
transport use. A call ID and password cannot substitute for TURN credentials.

Use an authorized issuer with a documented lifetime and relay policy.
The [converter test](../provider/ice/ice_test.go) uses a synthetic
`turn_server` object with the earlier field names. It verifies parsing
and transport selection locally. It makes no claim about live VK behavior.
