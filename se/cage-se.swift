// cage-se keeps cage's ID token signing key in the Secure Enclave (ADR-004).
//
// The key is a CryptoKit SecureEnclave.P256.Signing.PrivateKey. Its blob
// (dataRepresentation) is stored in a file: it is wrapped by the Secure
// Enclave and cannot be used on another machine. cage calls this helper over
// stdio, so the Go binary needs no cgo.
//
//   cage-se create <blob>      create a key, write its blob and print the public key
//   cage-se public-key <blob>  print the public key
//   cage-se sign <blob>        read a SHA-256 digest from stdin and print the signature
//
// The public key is printed as hex of x || y (64 bytes), and the signature as
// hex of r || s (64 bytes), each on one line.
import CryptoKit
import Foundation
import Security

func fail(_ message: String, code: Int32 = 1) -> Never {
    FileHandle.standardError.write(Data(("cage-se: " + message + "\n").utf8))
    exit(code)
}

func hex(_ data: Data) -> String {
    data.map { String(format: "%02x", $0) }.joined()
}

// A SHA-256 digest computed elsewhere. crypto.Signer in Go hands over the
// digest, not the message, so cage-se signs the digest as it is.
struct SHA256DigestBytes: Digest {
    static var byteCount: Int { 32 }
    let bytes: [UInt8]

    func withUnsafeBytes<R>(_ body: (UnsafeRawBufferPointer) throws -> R) rethrows -> R {
        try bytes.withUnsafeBytes(body)
    }

    func makeIterator() -> IndexingIterator<[UInt8]> { bytes.makeIterator() }

    var description: String { "SHA256DigestBytes" }
}

func load(_ path: String) -> SecureEnclave.P256.Signing.PrivateKey {
    guard let blob = FileManager.default.contents(atPath: path) else {
        fail("cannot read \(path)")
    }
    do {
        return try SecureEnclave.P256.Signing.PrivateKey(dataRepresentation: blob)
    } catch {
        fail("cannot load the key in \(path): \(error)")
    }
}

func create(_ path: String) {
    guard SecureEnclave.isAvailable else { fail("the Secure Enclave is not available") }
    // Usable without Touch ID, and after the first unlock even while the
    // screen is locked; never leaves this device.
    var cfError: Unmanaged<CFError>?
    guard let access = SecAccessControlCreateWithFlags(
        nil, kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly, .privateKeyUsage, &cfError)
    else {
        fail("cannot make the access control: \(String(describing: cfError?.takeRetainedValue()))")
    }
    let key: SecureEnclave.P256.Signing.PrivateKey
    do {
        key = try SecureEnclave.P256.Signing.PrivateKey(accessControl: access)
    } catch {
        fail("cannot create a key: \(error)")
    }
    // O_EXCL: never replace a key that exists. O_NOFOLLOW: never write
    // through a link someone placed there.
    let fd = open(path, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW, 0o600)
    guard fd >= 0 else { fail("cannot create \(path): \(String(cString: strerror(errno)))") }
    let blob = key.dataRepresentation
    let written = blob.withUnsafeBytes { write(fd, $0.baseAddress, $0.count) }
    if written != blob.count || fsync(fd) != 0 || close(fd) != 0 {
        unlink(path)
        fail("cannot write \(path)")
    }
    print(hex(key.publicKey.rawRepresentation))
}

func sign(_ path: String) {
    let input = FileHandle.standardInput.readDataToEndOfFile()
    guard input.count == SHA256DigestBytes.byteCount else {
        fail("expected a \(SHA256DigestBytes.byteCount)-byte SHA-256 digest on stdin, got \(input.count) bytes")
    }
    let key = load(path)
    do {
        let signature = try key.signature(for: SHA256DigestBytes(bytes: [UInt8](input)))
        print(hex(signature.rawRepresentation))
    } catch {
        fail("cannot sign: \(error)")
    }
}

let usage = """
    usage: cage-se create <blob>
           cage-se public-key <blob>
           cage-se sign <blob>   (reads a SHA-256 digest from stdin)
    """

let args = CommandLine.arguments
guard args.count == 3 else { fail(usage, code: 2) }
switch args[1] {
case "create": create(args[2])
case "public-key": print(hex(load(args[2]).publicKey.rawRepresentation))
case "sign": sign(args[2])
default: fail(usage, code: 2)
}
