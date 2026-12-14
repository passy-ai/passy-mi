import SwiftUI

/// The reference's brand marks as vectors, not scaled bitmaps.
///
/// Why these paths live in Swift: the panel used to ship the artwork as SVG files
/// and load them through `NSImage`. `NSImage` rasterises an SVG representation when
/// it draws, and the panel handed it a 24pt image before SwiftUI shrank the result to
/// 12 to 16pt. Every mark was resampled at exactly the sizes where the panel reads it,
/// so the marks looked blurred and approximate next to the reference. The reference's
/// own path data is the ground truth, so it lives here and renders through SwiftUI's
/// `Path` with no intermediate image at any size.
///
/// Where they came from: copied character for character from the design reference's
/// `components/BrandMark.tsx` and `components/PassyMark.tsx`. The artwork there is
/// simple-icons path data, with one exception: codex comes from an in-house agent set.
/// The three marks with no official redistributable
/// path, GLM, Grok and Groq, stay letter tiles, exactly as they do in the reference.
///
/// The reference's sizes, for callers: list rows draw 16, secondary rows 12, `KeyStep`
/// and the menu bar draw 18, and the panel's own custom-provider row uses the Passy
/// mark at the row size.

/// Every brand the reference can draw. The order matches the reference type.
enum BrandKey: String, CaseIterable, Sendable {
    case claude
    case codex
    case cursor
    case githubcopilot
    /// Kiro's own ghost, traced from the icon on kiro.dev and scaled from its 1200pt canvas
    /// to the 24pt one here. The plate and the eyes are dropped: this grid fills one ink.
    case kiro
    /// Antigravity is Google's, but it is not Gemini's mark: the row was wearing the Gemini
    /// spark because nothing here carried the real one, and the artwork was in the bundle.
    case antigravity
    /// Cline, Trae and Warp shipped as SVG files in `Resources/Logos` while the catalogue
    /// had no reference case for them, so the panel rasterised a vendor mark that has clean
    /// vector data. These paths are those files' own `d` attributes.
    case cline
    case trae
    case warp
    /// Kiro has no artwork in the bundle and no redistributable path anywhere on this
    /// machine. A letter tile is the honest answer and is what the reference does too.
    case opencode
    /// Devin has no redistributable artwork on this machine and none in the bundle, so it is a
    /// letter tile: the reference's own answer for a brand it cannot draw.
    case devin
    case commandcode
    case googlegemini
    case grok
    case glm
    case kimi
    case qwen
    case xiaomi
    case nvidia
    case meta
    case mistralai
    case deepseek
    case groq
    case openrouter
    case custom
}

/// SVG path data in a 24 by 24 user space, for every brand that has an official
/// mark. GLM, Grok and Groq intentionally have no entry: their reference rendering
/// is the letter tile in `FALLBACK`.
let PATHS: [BrandKey: String] = [
    .claude: "m4.7144 15.9555 4.7174-2.6471.079-.2307-.079-.1275h-.2307l-.7893-.0486-2.6956-.0729-2.3375-.0971-2.2646-.1214-.5707-.1215-.5343-.7042.0546-.3522.4797-.3218.686.0608 1.5179.1032 2.2767.1578 1.6514.0972 2.4468.255h.3886l.0546-.1579-.1336-.0971-.1032-.0972L6.973 9.8356l-2.55-1.6879-1.3356-.9714-.7225-.4918-.3643-.4614-.1578-1.0078.6557-.7225.8803.0607.2246.0607.8925.686 1.9064 1.4754 2.4893 1.8336.3643.3035.1457-.1032.0182-.0728-.164-.2733-1.3539-2.4467-1.445-2.4893-.6435-1.032-.17-.6194c-.0607-.255-.1032-.4674-.1032-.7285L6.287.1335 6.6997 0l.9957.1336.419.3642.6192 1.4147 1.0018 2.2282 1.5543 3.0296.4553.8985.2429.8318.091.255h.1579v-.1457l.1275-1.706.2368-2.0947.2307-2.6957.0789-.7589.3764-.9107.7468-.4918.5828.2793.4797.686-.0668.4433-.2853 1.8517-.5586 2.9021-.3643 1.9429h.2125l.2429-.2429.9835-1.3053 1.6514-2.0643.7286-.8196.85-.9046.5464-.4311h1.0321l.759 1.1293-.34 1.1657-1.0625 1.3478-.8804 1.1414-1.2628 1.7-.7893 1.36.0729.1093.1882-.0183 2.8535-.607 1.5421-.2794 1.8396-.3157.8318.3886.091.3946-.3278.8075-1.967.4857-2.3072.4614-3.4364.8136-.0425.0304.0486.0607 1.5482.1457.6618.0364h1.621l3.0175.2247.7892.522.4736.6376-.079.4857-1.2142.6193-1.6393-.3886-3.825-.9107-1.3113-.3279h-.1822v.1093l1.0929 1.0686 2.0035 1.8092 2.5075 2.3314.1275.5768-.3218.4554-.34-.0486-2.2039-1.6575-.85-.7468-1.9246-1.621h-.1275v.17l.4432.6496 2.3436 3.5214.1214 1.0807-.17.3521-.6071.2125-.6679-.1214-1.3721-1.9246L14.38 17.959l-1.1414-1.9428-.1397.079-.674 7.2552-.3156.3703-.7286.2793-.6071-.4614-.3218-.7468.3218-1.4753.3886-1.9246.3157-1.53.2853-1.9004.17-.6314-.0121-.0425-.1397.0182-1.4328 1.9672-2.1796 2.9446-1.7243 1.8456-.4128.164-.7164-.3704.0667-.6618.4008-.5889 2.386-3.0357 1.4389-1.882.929-1.0868-.0062-.1579h-.0546l-6.3385 4.1164-1.1293.1457-.4857-.4554.0608-.7467.2307-.2429 1.9064-1.3114Z",
    .codex: "M22.2819 9.8211a5.9847 5.9847 0 0 0-.5157-4.9108 6.0462 6.0462 0 0 0-6.5098-2.9A6.0651 6.0651 0 0 0 4.9807 4.1818a5.9847 5.9847 0 0 0-3.9977 2.9 6.0462 6.0462 0 0 0 .7427 7.0966 5.98 5.98 0 0 0 .511 4.9107 6.051 6.051 0 0 0 6.5146 2.9001A5.9847 5.9847 0 0 0 13.2599 24a6.0557 6.0557 0 0 0 5.7718-4.2058 5.9894 5.9894 0 0 0 3.9977-2.9001 6.0557 6.0557 0 0 0-.7475-7.0729zm-9.022 12.6081a4.4755 4.4755 0 0 1-2.8764-1.0408l.1419-.0804 4.7783-2.7582a.7948.7948 0 0 0 .3927-.6813v-6.7369l2.02 1.1686a.071.071 0 0 1 .038.052v5.5826a4.504 4.504 0 0 1-4.4945 4.4944zm-9.6607-4.1254a4.4708 4.4708 0 0 1-.5346-3.0137l.142.0852 4.783 2.7582a.7712.7712 0 0 0 .7806 0l5.8428-3.3685v2.3324a.0804.0804 0 0 1-.0332.0615L9.74 19.9502a4.4992 4.4992 0 0 1-6.1408-1.6464zM2.3408 7.8956a4.485 4.485 0 0 1 2.3655-1.9728V11.6a.7664.7664 0 0 0 .3879.6765l5.8144 3.3543-2.0201 1.1685a.0757.0757 0 0 1-.071 0l-4.8303-2.7865A4.504 4.504 0 0 1 2.3408 7.872zm16.5963 3.8558L13.1038 8.364 15.1192 7.2a.0757.0757 0 0 1 .071 0l4.8303 2.7913a4.4944 4.4944 0 0 1-.6765 8.1042v-5.6772a.79.79 0 0 0-.407-.667zm2.0107-3.0231l-.142-.0852-4.7735-2.7818a.7759.7759 0 0 0-.7854 0L9.409 9.2297V6.8974a.0662.0662 0 0 1 .0284-.0615l4.8303-2.7866a4.4992 4.4992 0 0 1 6.6802 4.66zM8.3065 12.863l-2.02-1.1638a.0804.0804 0 0 1-.038-.0567V6.0742a4.4992 4.4992 0 0 1 7.3757-3.4537l-.142.0805L8.704 5.459a.7948.7948 0 0 0-.3927.6813zm1.0976-2.3654l2.602-1.4998 2.6069 1.4998v2.9994l-2.5974 1.4997-2.6067-1.4997Z",
    .cursor: "M11.503.131 1.891 5.678a.84.84 0 0 0-.42.726v11.188c0 .3.162.575.42.724l9.609 5.55a1 1 0 0 0 .998 0l9.61-5.55a.84.84 0 0 0 .42-.724V6.404a.84.84 0 0 0-.42-.726L12.497.131a1.01 1.01 0 0 0-.996 0M2.657 6.338h18.55c.263 0 .43.287.297.515L12.23 22.918c-.062.107-.229.064-.229-.06V12.335a.59.59 0 0 0-.295-.51l-9.11-5.257c-.109-.063-.064-.23.061-.23",
    // Command Code's loops and center square are holes, so this mark fills
    // with the even-odd rule; see `EVENODD`.
    .commandcode: "M6.7 1.2 C8.3 1.5 9.5 2.8 9.9 4.4 C9.9 4.7 9.9 5.1 9.9 5.9 L9.9 7 L12.3 7 L14.6 7 L14.7 5.8 C14.7 4.8 14.7 4.5 14.8 4.2 C15.1 3 15.9 2.1 17 1.5 C17.7 1.2 17.9 1.1 18.8 1.1 C19.5 1.1 19.6 1.1 20 1.3 C21.4 1.8 22.4 2.8 22.8 4.2 C22.9 4.8 22.9 5.7 22.8 6.2 C22.4 7.5 21.4 8.6 20.2 9.1 C19.7 9.3 19.3 9.3 18.1 9.3 L17 9.3 L17 11.7 L17 14 L18.2 14 C19.4 14.1 19.7 14.1 20.3 14.3 C21.5 14.8 22.5 16 22.8 17.2 C23 18.2 22.9 19.3 22.3 20.2 C22.1 20.7 21.3 21.4 20.8 21.7 C18.7 22.9 16.1 22.1 15 19.8 C14.7 19.2 14.7 18.9 14.7 17.5 L14.6 16.4 L12.3 16.4 L9.9 16.4 L9.9 17.5 C9.9 18.2 9.9 18.7 9.9 18.9 C9.6 20.5 8.4 21.7 6.9 22.1 C6.3 22.3 5.4 22.3 4.8 22.1 C2.3 21.4 1 18.6 2.2 16.3 C2.7 15.2 3.7 14.5 4.8 14.2 C5.2 14.1 5.4 14.1 6.4 14 L7.6 14 L7.6 11.7 L7.6 9.3 L6.5 9.3 C5.3 9.3 4.9 9.3 4.3 9 C1.9 8 1 5.1 2.4 2.9 C3 2.1 4 1.4 5 1.2 C5.4 1.1 6.2 1.1 6.7 1.2 Z M5.4 3.5 C4.5 3.8 3.9 4.7 4.1 5.6 C4.3 6.2 4.7 6.7 5.3 6.9 C5.5 7 5.7 7 6.6 7 L7.6 7 L7.6 5.9 C7.6 5.1 7.6 4.9 7.5 4.7 C7.3 4.1 6.8 3.7 6.3 3.5 C5.9 3.4 5.8 3.4 5.4 3.5 Z M18.4 3.5 C18 3.6 17.8 3.8 17.5 4 C17.1 4.5 17 4.6 17 5.9 L17 7 L17.9 7 C19.2 7 19.6 6.9 20 6.4 C20.4 6 20.5 5.8 20.5 5.2 C20.5 4.8 20.5 4.7 20.4 4.5 C20 3.7 19.1 3.3 18.4 3.5 Z M9.9 11.7 L9.9 14 L12.3 14 L14.6 14 L14.6 11.7 L14.6 9.3 L12.3 9.3 L9.9 9.3 L9.9 11.7 Z M5.3 16.5 C5 16.6 4.9 16.6 4.6 16.9 C3.7 17.7 4 19.2 5.1 19.7 C5.3 19.9 5.4 19.9 5.8 19.9 C6.4 19.9 6.7 19.8 7 19.4 C7.5 19 7.6 18.6 7.6 17.3 L7.6 16.4 L6.6 16.4 C5.7 16.4 5.5 16.4 5.3 16.5 Z M17 17.5 L17 18.6 L17.2 18.9 C17.4 19.3 17.6 19.6 18 19.7 C18.3 19.9 18.4 19.9 18.8 19.9 C19.2 19.9 19.2 19.9 19.5 19.7 C19.9 19.5 20.2 19.2 20.4 18.9 C20.5 18.6 20.5 18.5 20.5 18.1 C20.5 17.8 20.5 17.6 20.4 17.4 C20.2 17 19.9 16.8 19.5 16.6 L19.2 16.4 L18.1 16.4 L17 16.4 L17 17.5 Z",
    .antigravity: "M21.751 22.607c1.34 1.005 3.35.335 1.508-1.508C17.73 15.74 18.904 1 12.037 1 5.17 1 6.342 15.74.815 21.1c-2.01 2.009.167 2.511 1.507 1.506 5.192-3.517 4.857-9.714 9.715-9.714 4.857 0 4.522 6.197 9.714 9.715z",
    .kiro: "M7.971 16.378C6.326 20.021 9.830 20.935 12.413 18.803C13.174 21.193 16.021 19.409 17.045 17.556C19.296 13.471 18.386 9.307 18.153 8.447C16.553 2.589 8.552 2.579 7.176 8.477C6.853 9.511 6.848 10.684 6.669 11.901C6.580 12.517 6.510 12.910 6.277 13.556C6.137 13.928 5.954 14.256 5.655 14.813C5.198 15.678 5.392 17.342 7.757 16.478L7.981 16.378H7.971Z M12.722 10.987C12.067 10.987 11.967 10.202 11.967 9.735C11.967 9.312 12.042 8.980 12.186 8.766C12.310 8.577 12.494 8.483 12.722 8.483C12.951 8.483 13.150 8.577 13.289 8.771C13.448 8.989 13.532 9.322 13.532 9.735C13.532 10.520 13.229 10.987 12.728 10.987H12.722Z M15.425 10.987C14.769 10.987 14.670 10.202 14.670 9.735C14.670 9.312 14.744 8.980 14.888 8.766C15.012 8.577 15.196 8.483 15.425 8.483C15.653 8.483 15.852 8.577 15.991 8.771C16.150 8.989 16.235 9.322 16.235 9.735C16.235 10.520 15.932 10.987 15.430 10.987H15.425Z",
    .githubcopilot: "M23.922 16.997C23.061 18.492 18.063 22.02 12 22.02 5.937 22.02.939 18.492.078 16.997A.641.641 0 0 1 0 16.741v-2.869a.883.883 0 0 1 .053-.22c.372-.935 1.347-2.292 2.605-2.656.167-.429.414-1.055.644-1.517a10.098 10.098 0 0 1-.052-1.086c0-1.331.282-2.499 1.132-3.368.397-.406.89-.717 1.474-.952C7.255 2.937 9.248 1.98 11.978 1.98c2.731 0 4.767.957 6.166 2.093.584.235 1.077.546 1.474.952.85.869 1.132 2.037 1.132 3.368 0 .368-.014.733-.052 1.086.23.462.477 1.088.644 1.517 1.258.364 2.233 1.721 2.605 2.656a.841.841 0 0 1 .053.22v2.869a.641.641 0 0 1-.078.256Zm-11.75-5.992h-.344a4.359 4.359 0 0 1-.355.508c-.77.947-1.918 1.492-3.508 1.492-1.725 0-2.989-.359-3.782-1.259a2.137 2.137 0 0 1-.085-.104L4 11.746v6.585c1.435.779 4.514 2.179 8 2.179 3.486 0 6.565-1.4 8-2.179v-6.585l-.098-.104s-.033.045-.085.104c-.793.9-2.057 1.259-3.782 1.259-1.59 0-2.738-.545-3.508-1.492a4.359 4.359 0 0 1-.355-.508Zm2.328 3.25c.549 0 1 .451 1 1v2c0 .549-.451 1-1 1-.549 0-1-.451-1-1v-2c0-.549.451-1 1-1Zm-5 0c.549 0 1 .451 1 1v2c0 .549-.451 1-1 1-.549 0-1-.451-1-1v-2c0-.549.451-1 1-1Zm3.313-6.185c.136 1.057.403 1.913.878 2.497.442.544 1.134.938 2.344.938 1.573 0 2.292-.337 2.657-.751.384-.435.558-1.15.558-2.361 0-1.14-.243-1.847-.705-2.319-.477-.488-1.319-.862-2.824-1.025-1.487-.161-2.192.138-2.533.529-.269.307-.437.808-.438 1.578v.021c0 .265.021.562.063.893Zm-1.626 0c.042-.331.063-.628.063-.894v-.02c-.001-.77-.169-1.271-.438-1.578-.341-.391-1.046-.69-2.533-.529-1.505.163-2.347.537-2.824 1.025-.462.472-.705 1.179-.705 2.319 0 1.211.175 1.926.558 2.361.365.414 1.084.751 2.657.751 1.21 0 1.902-.394 2.344-.938.475-.584.742-1.44.878-2.497Z",
    .opencode: "M22 24H2V0h20zM17 4.8H7v14.4h10z",
    .googlegemini: "M11.04 19.32Q12 21.51 12 24q0-2.49.93-4.68.96-2.19 2.58-3.81t3.81-2.55Q21.51 12 24 12q-2.49 0-4.68-.93a12.3 12.3 0 0 1-3.81-2.58 12.3 12.3 0 0 1-2.58-3.81Q12 2.49 12 0q0 2.49-.96 4.68-.93 2.19-2.55 3.81a12.3 12.3 0 0 1-3.81 2.58Q2.49 12 0 12q2.49 0 4.68.96 2.19.93 3.81 2.55t2.55 3.81",
    .kimi: "M21.765.351C22.998.351 24 1.353 24 2.586S22.998 4.82 21.765 4.82h-1.974c-.15 0-.26-.12-.26-.26V2.586A2.237 2.237 0 0 1 21.765.35M9.41 13.388l8.447-8.377c.16-.16.07-.471-.14-.471h-4.55s-.1.02-.14.06l-9.099 9.029c-.14.14-.35.02-.35-.21V4.81c0-.15-.1-.27-.221-.27H.22c-.12 0-.22.12-.22.27v18.57c0 .15.1.27.22.27h3.137c.12 0 .22-.12.22-.27v-3.79c0-.08.03-.16.08-.21l2.826-2.796c.07-.07.16-.08.241-.03l7.546 5.551a8.9 8.9 0 0 0 4.018 1.493c.12.01.23-.11.23-.27V19.76c0-.14-.08-.25-.19-.26a5.8 5.8 0 0 1-2.355-.942l-6.533-4.73c-.14-.09-.15-.32-.03-.441",
    .qwen: "M23.919 14.545 20.817 9.17l1.47-2.544a.56.56 0 0 0 0-.566l-1.633-2.83a.57.57 0 0 0-.49-.283h-6.207L12.487.402a.57.57 0 0 0-.49-.284H8.732a.56.56 0 0 0-.49.284L5.139 5.775h-2.94a.56.56 0 0 0-.49.284L.077 8.887a.56.56 0 0 0 0 .567L3.18 14.83l-1.47 2.545a.56.56 0 0 0 0 .566l1.634 2.83a.57.57 0 0 0 .49.283h6.205l1.47 2.545a.57.57 0 0 0 .49.284h3.266a.57.57 0 0 0 .49-.284l3.104-5.375h2.94a.57.57 0 0 0 .49-.283l1.634-2.828a.55.55 0 0 0-.004-.568M8.733.686l1.634 2.828-1.634 2.828H21.8L20.164 9.17H7.425L5.63 6.06Zm1.306 19.801-6.205-.002 1.634-2.83h3.265L2.201 6.344h3.267q3.182 5.517 6.367 11.032zm10.124-5.66L18.53 12l-6.532 11.315-1.634-2.83c2.129-3.673 4.25-7.351 6.373-11.028h3.592l3.102 5.374z",
    .xiaomi: "M12 0C8.016 0 4.756.255 2.493 2.516.23 4.776 0 8.033 0 12.012c0 3.98.23 7.235 2.494 9.497C4.757 23.77 8.017 24 12 24c3.983 0 7.243-.23 9.506-2.491C23.77 19.247 24 15.99 24 12.012c0-3.984-.233-7.243-2.502-9.504C19.234.252 15.978 0 12 0zM4.906 7.405h5.624c1.47 0 3.007.068 3.764.827.746.746.827 2.233.83 3.676v4.54a.15.15 0 0 1-.152.147h-1.947a.15.15 0 0 1-.152-.148V11.83c-.002-.806-.048-1.634-.464-2.051-.358-.36-1.026-.441-1.72-.458H7.158a.15.15 0 0 0-.151.147v6.98a.15.15 0 0 1-.152.148H4.906a.15.15 0 0 1-.15-.148V7.554a.15.15 0 0 1 .15-.149zm12.131 0h1.949a.15.15 0 0 1 .15.15v8.892a.15.15 0 0 1-.15.148h-1.949a.15.15 0 0 1-.151-.148V7.554a.15.15 0 0 1 .151-.149zM8.92 10.948h2.046c.083 0 .15.066.15.147v5.352a.15.15 0 0 1-.15.148H8.92a.15.15 0 0 1-.152-.148v-5.352a.15.15 0 0 1 .152-.147Z",
    .nvidia: "M8.948 8.798v-1.43a6.7 6.7 0 0 1 .424-.018c3.922-.124 6.493 3.374 6.493 3.374s-2.774 3.851-5.75 3.851c-.398 0-.787-.062-1.158-.185v-4.346c1.528.185 1.837.857 2.747 2.385l2.04-1.714s-1.492-1.952-4-1.952a6.016 6.016 0 0 0-.796.035m0-4.735v2.138l.424-.027c5.45-.185 9.01 4.47 9.01 4.47s-4.08 4.964-8.33 4.964c-.37 0-.733-.035-1.095-.097v1.325c.3.035.61.062.91.062 3.957 0 6.82-2.023 9.593-4.408.459.371 2.34 1.263 2.73 1.652-2.633 2.208-8.772 3.984-12.253 3.984-.335 0-.653-.018-.971-.053v1.864H24V4.063zm0 10.326v1.131c-3.657-.654-4.673-4.46-4.673-4.46s1.758-1.944 4.673-2.262v1.237H8.94c-1.528-.186-2.73 1.245-2.73 1.245s.68 2.412 2.739 3.11M2.456 10.9s2.164-3.197 6.5-3.533V6.201C4.153 6.59 0 10.653 0 10.653s2.35 6.802 8.948 7.42v-1.237c-4.84-.6-6.492-5.936-6.492-5.936z",
    .meta: "M6.915 4.03c-1.968 0-3.683 1.28-4.871 3.113C.704 9.208 0 11.883 0 14.449c0 .706.07 1.369.21 1.973a6.624 6.624 0 0 0 .265.86 5.297 5.297 0 0 0 .371.761c.696 1.159 1.818 1.927 3.593 1.927 1.497 0 2.633-.671 3.965-2.444.76-1.012 1.144-1.626 2.663-4.32l.756-1.339.186-.325c.061.1.121.196.183.3l2.152 3.595c.724 1.21 1.665 2.556 2.47 3.314 1.046.987 1.992 1.22 3.06 1.22 1.075 0 1.876-.355 2.455-.843a3.743 3.743 0 0 0 .81-.973c.542-.939.861-2.127.861-3.745 0-2.72-.681-5.357-2.084-7.45-1.282-1.912-2.957-2.93-4.716-2.93-1.047 0-2.088.467-3.053 1.308-.652.57-1.257 1.29-1.82 2.05-.69-.875-1.335-1.547-1.958-2.056-1.182-.966-2.315-1.303-3.454-1.303zm10.16 2.053c1.147 0 2.188.758 2.992 1.999 1.132 1.748 1.647 4.195 1.647 6.4 0 1.548-.368 2.9-1.839 2.9-.58 0-1.027-.23-1.664-1.004-.496-.601-1.343-1.878-2.832-4.358l-.617-1.028a44.908 44.908 0 0 0-1.255-1.98c.07-.109.141-.224.211-.327 1.12-1.667 2.118-2.602 3.358-2.602zm-10.201.553c1.265 0 2.058.791 2.675 1.446.307.327.737.871 1.234 1.579l-1.02 1.566c-.757 1.163-1.882 3.017-2.837 4.338-1.191 1.649-1.81 1.817-2.486 1.817-.524 0-1.038-.237-1.383-.794-.263-.426-.464-1.13-.464-2.046 0-2.221.63-4.535 1.66-6.088.454-.687.964-1.226 1.533-1.533a2.264 2.264 0 0 1 1.088-.285z",
    .mistralai: "M17.143 3.429v3.428h-3.429v3.429h-3.428V6.857H6.857V3.43H3.43v13.714H0v3.428h10.286v-3.428H6.857v-3.429h3.429v3.429h3.429v-3.429h3.428v3.429h-3.428v3.428H24v-3.428h-3.43V3.429z",
    .deepseek: "M23.748 4.651c-.254-.124-.364.113-.512.233-.051.04-.094.09-.137.137-.372.397-.806.657-1.373.626-.829-.046-1.537.214-2.163.848-.133-.782-.575-1.248-1.247-1.548-.352-.155-.708-.311-.955-.65-.172-.24-.219-.509-.305-.774-.055-.16-.11-.323-.293-.35-.2-.031-.278.136-.356.276-.313.572-.434 1.202-.422 1.84.027 1.436.633 2.58 1.838 3.393.137.094.172.187.129.323-.082.28-.18.553-.266.833-.055.179-.137.218-.328.14a5.5 5.5 0 0 1-1.737-1.179c-.857-.828-1.631-1.743-2.597-2.46a12 12 0 0 0-.689-.47c-.985-.957.13-1.743.387-1.836.27-.098.094-.433-.778-.428-.872.003-1.67.295-2.687.685a3 3 0 0 1-.465.136 9.6 9.6 0 0 0-2.883-.101c-1.885.21-3.39 1.1-4.497 2.622C.082 8.776-.231 10.854.152 13.02c.403 2.284 1.568 4.175 3.36 5.653 1.857 1.533 3.997 2.284 6.438 2.14 1.482-.085 3.132-.284 4.994-1.86.47.234.962.328 1.78.398.629.058 1.235-.031 1.705-.129.735-.155.684-.836.418-.961-2.155-1.004-1.682-.595-2.112-.926 1.095-1.295 2.768-3.598 3.284-6.733.05-.346.115-.834.108-1.114-.004-.171.035-.238.23-.257a4.2 4.2 0 0 0 1.545-.475c1.397-.763 1.96-2.016 2.093-3.517.02-.23-.004-.467-.247-.588M11.58 18.168c-2.088-1.642-3.101-2.183-3.52-2.16-.39.024-.32.472-.234.763.09.288.207.487.371.74.114.167.192.416-.113.603-.673.416-1.842-.14-1.897-.168-1.361-.801-2.5-1.86-3.301-3.306-.775-1.393-1.225-2.888-1.299-4.482-.02-.385.094-.522.477-.592a4.7 4.7 0 0 1 1.53-.038c2.131.311 3.946 1.264 5.467 2.774.868.86 1.525 1.887 2.202 2.89.72 1.066 1.494 2.082 2.48 2.915.348.291.626.513.892.677-.802.09-2.14.109-3.055-.615zm1.001-6.44a.306.306 0 0 1 .415-.287.3.3 0 0 1 .113.074.3.3 0 0 1 .086.214c0 .17-.136.307-.308.307a.303.303 0 0 1-.306-.307m3.11 1.596c-.2.081-.4.151-.591.16a1.25 1.25 0 0 1-.798-.254c-.274-.23-.47-.358-.551-.758a1.7 1.7 0 0 1 .015-.588c.07-.327-.007-.537-.238-.727-.188-.156-.426-.199-.689-.199a.6.6 0 0 1-.254-.078.253.253 0 0 1-.114-.358 1 1 0 0 1 .192-.21c.356-.202.767-.136 1.146.016.352.144.618.408 1.001.782.392.451.462.576.685.915.176.264.336.536.446.848.066.194-.02.353-.25.45",
    .openrouter: "M16.778 1.844v1.919q-.569-.026-1.138-.032-.708-.008-1.415.037c-1.93.126-4.023.728-6.149 2.237-2.911 2.066-2.731 1.95-4.14 2.75-.396.223-1.342.574-2.185.798-.841.225-1.753.333-1.751.333v4.229s.768.108 1.61.333c.842.224 1.789.575 2.185.799 1.41.798 1.228.683 4.14 2.75 2.126 1.509 4.22 2.11 6.148 2.236.88.058 1.716.041 2.555.005v1.918l7.222-4.168-7.222-4.17v2.176c-.86.038-1.611.065-2.278.021-1.364-.09-2.417-.357-3.979-1.465-2.244-1.593-2.866-2.027-3.68-2.508.889-.518 1.449-.906 3.822-2.59 1.56-1.109 2.614-1.377 3.978-1.466.667-.044 1.418-.017 2.278.02v2.176L24 6.014Z",
    .cline: "m23.365 13.556-1.442-2.895V8.994c0-2.764-2.218-5.002-4.954-5.002h-2.464c.178-.367.276-.779.276-1.213A2.77 2.77 0 0 0 12.018 0a2.77 2.77 0 0 0-2.763 2.779c0 .434.098.846.276 1.213H7.067c-2.736 0-4.954 2.238-4.954 5.002v1.667L.64 13.549c-.149.29-.149.636 0 .927l1.472 2.855v1.667C2.113 21.762 4.33 24 7.067 24h9.902c2.736 0 4.954-2.238 4.954-5.002V17.33l1.44-2.865c.143-.286.143-.622.002-.91m-12.854 2.36a2.27 2.27 0 0 1-2.261 2.273 2.27 2.27 0 0 1-2.261-2.273v-4.042A2.27 2.27 0 0 1 8.249 9.6a2.267 2.267 0 0 1 2.262 2.274zm7.285 0a2.27 2.27 0 0 1-2.26 2.273 2.27 2.27 0 0 1-2.262-2.273v-4.042A2.267 2.267 0 0 1 15.535 9.6a2.267 2.267 0 0 1 2.261 2.274z",
    .trae: "M24 20.5H3.5V17H0V3.5h24ZM3.5 17h17V7h-17Zm8.5-5-2.5 2.5L7 12l2.5-2.5Zm7 0-2.5 2.5L14 12l2.5-2.5z",
    .warp: "M12.035 2.723h9.253A2.712 2.712 0 0 1 24 5.435v10.529a2.712 2.712 0 0 1-2.712 2.713H8.047Zm-1.681 2.6L6.766 19.677h5.598l-.399 1.6H2.712A2.712 2.712 0 0 1 0 18.565V8.036a2.712 2.712 0 0 1 2.712-2.712Z",
]

/// The brand's colour, used for the letter tile and nowhere else. The marks
/// themselves take the ambient foreground style, as the reference's `currentColor`
/// does, so a row can tint them like text.
let BRAND_COLOUR: [BrandKey: String] = [
    .claude: "#D97757",
    .codex: "#0A0A0A",
    .cursor: "#0A0A0A",
    .antigravity: "#3186FF",
    .cline: "#0A0A0A",
    .trae: "#0B0B0F",
    .warp: "#0B0B0F",
    .githubcopilot: "#0A0A0A",
    .kiro: "#9046FF",
    .opencode: "#0A0A0A",
    .devin: "#0A0A0A",
    .commandcode: "#0A0A0A",
    .googlegemini: "#4285F4",
    .grok: "#0A0A0A",
    .glm: "#3859FF",
    .kimi: "#0A0A0A",
    .qwen: "#615CED",
    .xiaomi: "#FF6900",
    .nvidia: "#76B900",
    .meta: "#0866FF",
    .mistralai: "#FA520F",
    .deepseek: "#4D6BFE",
    .groq: "#F55036",
    .openrouter: "#6467F2",
    .custom: "#6B6B6B",
]

/// The marks with no official path. A letter tile is an honest placeholder, and
/// the reference uses the same three letters.
let FALLBACK: [BrandKey: String] = [
    .devin: "D",
    .glm: "G",
    .grok: "G",
    .groq: "G",
]

/// Marks whose contours include holes and therefore need the even-odd fill rule.
let EVENODD: Set<BrandKey> = [.commandcode, .kiro]

/// The Passy mark: three rising bars in a 13 by 13 box. The geometry is the
/// reference's `PassyMark.tsx` verbatim, including the 1 unit corner radius.
private let passyBars: [(x: CGFloat, y: CGFloat, width: CGFloat, height: CGFloat)] = [
    (0.8, 4, 2.6, 5),
    (5.2, 2, 2.6, 9),
    (9.6, 0, 2.6, 13),
]

/// A brand mark at `size`, filled with the ambient foreground style.
///
/// A brand with a path is drawn through `SVGPath` and scaled from its 24 unit
/// viewBox. A brand without one falls back to the reference's letter tile, and
/// `custom` draws the Passy mark, because there is no third party to credit.
///
/// The reference tints the custom mark to 86 percent ink on a row; callers that
/// want that can apply `.opacity(0.86)` to this view.
struct BrandMarkView: View {
    var brand: BrandKey
    var size: CGFloat = 16

    var body: some View {
        Group {
            if brand == .custom {
                passyMark
            } else if let data = PATHS[brand] {
                let path = SVGPath.path(from: data)
                // Scaled about its own box, not the 24 unit canvas. Most of these paths fill
                // their viewBox and the two are the same thing, but a few are drawn inside a
                // taller or narrower silhouette and their whitespace is not part of the mark:
                // Kiro's ghost spans 45 percent of the canvas's width and 66 of its height, so
                // scaling by the canvas left it at two thirds of the size of every mark beside
                // it, with its eyes gone at 15pt. The reference's own paths are the marks, not
                // their margins, so the box is what gets fitted.
                let box = path.boundingRect
                let fit = Self.fit(for: brand, box: box, into: size)
                path
                    .applying(fit)
                    .fill(.foreground, style: FillStyle(eoFill: EVENODD.contains(brand)))
            } else {
                fallbackTile
            }
        }
        .frame(width: size, height: size)
        .accessibilityHidden(true)
    }

    /// Marks whose drawn shape sits well inside its 24 unit canvas, scaled to their own box.
    ///
    /// Every other path here was authored to fill its canvas, so fitting the canvas and
    /// fitting the mark are the same transform and those marks stay pixel for pixel. A path
    /// traced from artwork that carries its own margins is the exception, and scaling it by
    /// the canvas ships the margin as if it were part of the mark.
    ///
    /// Kiro: the ghost spans 45 percent of the canvas's width and 66 of its height, so it
    /// printed at two thirds the size of the mark beside it and its eyes — 0.75 units across,
    /// which is under a point at 15pt — did not survive. `--marks` is what showed it, and the
    /// measured fill is 23 percent against 30 to 40 for the rest.
    private static let trimmed: Set<BrandKey> = [.kiro]

    private static func fit(for brand: BrandKey, box: CGRect, into size: CGFloat) -> CGAffineTransform {
        let plain = CGAffineTransform(scaleX: size / 24, y: size / 24)
        guard trimmed.contains(brand), box.width > 0, box.height > 0 else { return plain }
        let scale = min(size / box.width, size / box.height)
        return CGAffineTransform(translationX: -box.midX, y: -box.midY)
            .concatenating(CGAffineTransform(scaleX: scale, y: scale))
            .concatenating(CGAffineTransform(translationX: size / 2, y: size / 2))
    }

    /// The app's own mark, sized from its 13 unit box so the bars keep the
    /// reference's proportions instead of shrinking into their whitespace.
    private var passyMark: some View {
        let scale = size / 13
        var path = Path()
        for bar in passyBars {
            path.addRoundedRect(
                in: CGRect(
                    x: bar.x * scale,
                    y: bar.y * scale,
                    width: bar.width * scale,
                    height: bar.height * scale
                ),
                cornerSize: CGSize(width: scale, height: scale)
            )
        }
        return path.fill(.foreground)
    }

    /// The reference's letterform placeholder: a 5pt rounded tile in the brand
    /// colour with a white, bold letter at 0.55 of the mark size.
    private var fallbackTile: some View {
        ZStack {
            RoundedRectangle(cornerRadius: 5, style: .continuous)
                .fill(Self.tileColour(for: brand))
            Text(FALLBACK[brand] ?? "?")
                .font(.system(size: size * 0.55, weight: .bold))
                .foregroundStyle(.white)
        }
    }

    private static func tileColour(for brand: BrandKey) -> Color {
        guard let hex = BRAND_COLOUR[brand], hex.count == 7,
              let value = UInt32(String(hex.dropFirst()), radix: 16)
        else { return .gray }
        return Color(
            .sRGB,
            red: Double((value >> 16) & 0xFF) / 255,
            green: Double((value >> 8) & 0xFF) / 255,
            blue: Double(value & 0xFF) / 255,
            opacity: 1
        )
    }
}
