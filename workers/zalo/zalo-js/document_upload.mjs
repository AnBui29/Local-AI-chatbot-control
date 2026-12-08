import path from "node:path";
import * as XLSX from "xlsx";

const OLE_SIGNATURE = Buffer.from("d0cf11e0a1b11ae1", "hex");
const OOXML_MARKERS = new Map([
  ["xlsx", Buffer.from("xl/workbook.xml")],
  ["docx", Buffer.from("word/document.xml")],
  ["pptx", Buffer.from("ppt/presentation.xml")],
]);

function hasPrefix(data, prefix) {
  return data.length >= prefix.length && data.subarray(0, prefix.length).equals(prefix);
}

function isZip(data) {
  return data.length >= 4
    && data[0] === 0x50
    && data[1] === 0x4b
    && [0x03, 0x05, 0x07].includes(data[2])
    && [0x04, 0x06, 0x08].includes(data[3]);
}

function officePackageType(data) {
  if (!isZip(data)) return "";
  for (const [extension, marker] of OOXML_MARKERS) {
    if (data.includes(marker)) return extension;
  }
  return "";
}

function isRawBiffWorkbook(data) {
  if (data.length < 8 || data[0] !== 0x09) return false;
  return [0x00, 0x02, 0x04, 0x08].includes(data[1]);
}

function decodedText(data) {
  if (data.length >= 2 && data[0] === 0xff && data[1] === 0xfe) {
    return data.subarray(2).toString("utf16le");
  }
  return data.toString("utf8");
}

function legacySpreadsheetTextType(data) {
  const sample = decodedText(data.subarray(0, Math.min(data.length, 64 * 1024)));
  if (!sample || sample.includes("\u0000")) return "";
  const trimmed = sample.replace(/^\uFEFF/, "").trimStart();
  const lower = trimmed.slice(0, 4096).toLowerCase();
  if (/^(?:<!doctype\s+html|<html\b|<head\b|<table\b)/i.test(trimmed)) return "html";
  if (lower.includes("urn:schemas-microsoft-com:office:spreadsheet")
      || /^<\?xml[\s\S]*?<workbook\b/i.test(trimmed)) return "xml";

  const lines = trimmed.split(/\r?\n/).filter((line) => line.trim()).slice(0, 8);
  if (lines.length < 2) return "";
  for (const delimiter of ["\t", ",", ";"]) {
    const counts = lines.map((line) => line.split(delimiter).length - 1);
    if (counts[0] > 0 && counts.filter((count) => count === counts[0]).length >= 2) return "delimited";
  }
  return "";
}

function replaceExtension(filename, extension) {
  const currentExtension = path.extname(filename);
  const stem = currentExtension ? filename.slice(0, -currentExtension.length) : filename;
  return `${stem}.${extension}`;
}

function convertLegacySpreadsheet(data) {
  const workbook = XLSX.read(data, {
    type: "buffer",
    cellFormula: false,
    cellHTML: false,
    cellNF: false,
    cellStyles: false,
  });
  if (!workbook.SheetNames.length) throw new Error("Workbook does not contain a worksheet");
  return Buffer.from(XLSX.write(workbook, {
    type: "buffer",
    bookType: "xlsx",
    compression: true,
  }));
}

export function normalizeOutgoingDocument(data, filename, extension) {
  if (extension !== "xls" || hasPrefix(data, OLE_SIGNATURE) || isRawBiffWorkbook(data)) {
    return { data, filename, extension };
  }

  const packageType = officePackageType(data);
  if (packageType === "xlsx") {
    return { data, filename: replaceExtension(filename, "xlsx"), extension: "xlsx" };
  }
  if (packageType) {
    throw new Error(`Nội dung là tệp .${packageType}, không phải bảng tính .xls`);
  }

  if (legacySpreadsheetTextType(data)) {
    try {
      return {
        data: convertLegacySpreadsheet(data),
        filename: replaceExtension(filename, "xlsx"),
        extension: "xlsx",
      };
    } catch {
      throw new Error("Không thể chuyển tệp .xls này sang định dạng Excel chuẩn");
    }
  }

  throw new Error("Nội dung tài liệu không đúng với phần mở rộng .xls. Hãy mở tệp trong Excel và lưu lại dạng .xlsx");
}

export function validDocumentSignature(data, extension) {
  if (extension === "pdf") return data.subarray(0, 5).toString("ascii") === "%PDF-";
  if (["docx", "xlsx", "pptx"].includes(extension)) return officePackageType(data) === extension;
  if (["doc", "xls", "ppt"].includes(extension)) {
    return hasPrefix(data, OLE_SIGNATURE) || (extension === "xls" && isRawBiffWorkbook(data));
  }
  if (["txt", "csv"].includes(extension)) return !data.subarray(0, 4096).includes(0);
  return false;
}
