// Optional regeneration: swift scripts/build-macos-icon.swift
// Uses only macOS frameworks and the owner's unchanged, approved PNG artwork.
import AppKit
import ImageIO

let root = URL(fileURLWithPath: FileManager.default.currentDirectoryPath)
let directory = root.appendingPathComponent("build/AppIcon.iconset")
try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
for (name, pixels) in [("16x16",16), ("16x16@2x",32), ("32x32",32), ("32x32@2x",64),
                       ("128x128",128), ("128x128@2x",256), ("256x256",256),
                       ("256x256@2x",512), ("512x512",512), ("512x512@2x",1024)] {
    let file = pixels == 16 ? "AgentProxy-gateway-16.png" : "AgentProxy-gateway.png"
    let source = CGImageSourceCreateWithURL(root.appendingPathComponent("macos/Artwork/" + file) as CFURL, nil)!
    let image = CGImageSourceCreateImageAtIndex(source, 0, nil)!.copy(colorSpace: CGColorSpace(name: CGColorSpace.sRGB)!)!
    let context = CGContext(data: nil, width: pixels, height: pixels, bitsPerComponent: 8,
                            bytesPerRow: pixels * 4, space: CGColorSpace(name: CGColorSpace.sRGB)!,
                            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)!
    // 832-point tile within a 1024-point canvas; optical compensation at 16 px.
    let tile = pixels == 16 ? 14 : pixels * 13 / 16
    let inset = (pixels - tile) / 2
    context.interpolationQuality = .high
    context.draw(image, in: CGRect(x: inset, y: inset, width: tile, height: tile))
    let destination = CGImageDestinationCreateWithURL(directory.appendingPathComponent("icon_" + name + ".png") as CFURL, "public.png" as CFString, 1, nil)!
    CGImageDestinationAddImage(destination, context.makeImage()!, nil)
    guard CGImageDestinationFinalize(destination) else { exit(2) }
}
let process = Process()
process.executableURL = URL(fileURLWithPath: "/usr/bin/iconutil")
process.arguments = ["-c", "icns", directory.path, "-o", root.appendingPathComponent("macos/Resources/AppIcon.icns").path]
try process.run()
process.waitUntilExit()
guard process.terminationStatus == 0 else { exit(process.terminationStatus) }
