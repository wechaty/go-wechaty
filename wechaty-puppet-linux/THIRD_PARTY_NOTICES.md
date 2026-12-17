# Third-Party Notices

`wechaty-puppet-linux` includes protocol implementations, test vectors, and
dependencies governed by the following third-party notices.

## MIT License Components

Portions of the native protocol implementation and test fixtures are derived
from the following MIT-licensed works:

- **thisnick/agent-wechat** (`https://github.com/thisnick/agent-wechat`)
  Copyright (c) 2026 Nick Yu and contributors.
- **Citizen Lab wechat-security-report** (`https://github.com/citizenlab/wechat-security-report`)
  AES-GCM known-answer test vector reproduced from `code/outer.py`.
  Copyright (c) 2025 Mona Wang.
- **skip2/go-qrcode** (`https://github.com/skip2/go-qrcode`)
  Test QR fixtures.
  Copyright (c) 2014 Tom Harwood.

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.

## agent-wechat Protocol Constants

The MMTLS verification pins and business ECDH/signature pins bundled in
`internal/protocol/mmtls/pins.json` and `internal/protocol/business/pins.json`
are public protocol constants from the Linux 4.1.13.26 default configuration.
They are not account credentials.

## golang.org/x/image

WebP image decoding uses [`golang.org/x/image`](https://pkg.go.dev/golang.org/x/image),
licensed under the BSD 3-Clause License.
