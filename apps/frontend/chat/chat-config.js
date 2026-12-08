/* Shared chat policy. New bot instances use this same contract automatically. */
window.BcpChatConfig = Object.freeze({
  initialMessageLimit: 20,
  olderMessageLimit: 20,
  previewMaxEdge: 1280,
  previewQuality: 0.72,
  uploadMaxEdge: 2048,
  uploadQuality: 0.9,
  acceptedImageTypes: "image/jpeg,image/png,image/webp,image/gif,video/mp4,video/webm,video/quicktime,audio/mpeg,audio/mp4,application/pdf",
});
