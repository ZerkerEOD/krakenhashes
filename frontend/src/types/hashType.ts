// Known John-the-Ripper input converters. The backend only requires a
// non-empty string, but these are the kinds admins seed today (verbatim is the
// default: the stored hash is passed to John unchanged).
export type JohnInputKind = 'verbatim' | 'netntlm' | 'hash_salt' | 'pwdump';

export const JOHN_INPUT_KINDS: JohnInputKind[] = ['verbatim', 'netntlm', 'hash_salt', 'pwdump'];

export interface HashType {
  id: number;
  name: string;
  description?: string | null;
  example?: string | null;
  needs_processing: boolean;
  processing_logic?: string | null;
  is_enabled: boolean;
  slow: boolean;
  is_salted: boolean;
  // John the Ripper mapping. Null formats mean John cannot crack the type.
  john_format?: string | null;
  john_opencl_format?: string | null;
  hashcat_supported: boolean;
  john_input_kind: string;
  // Minimum John build version a John format for this type needs (e.g.
  // "1.9.0-jumbo-1"). Null/empty = no floor. Descriptive only in this pass.
  john_min_version?: string | null;
}

export interface HashTypeCreateRequest {
  id: number;
  name: string;
  description?: string | null;
  example?: string | null;
  needs_processing: boolean;
  processing_logic?: string | null;
  is_enabled: boolean;
  slow: boolean;
  is_salted: boolean;
  john_format?: string | null;
  john_opencl_format?: string | null;
  hashcat_supported: boolean;
  john_input_kind: string;
  john_min_version?: string | null;
}

export interface HashTypeUpdateRequest {
  name: string;
  description?: string | null;
  example?: string | null;
  needs_processing: boolean;
  processing_logic?: string | null;
  is_enabled: boolean;
  slow: boolean;
  is_salted: boolean;
  john_format?: string | null;
  john_opencl_format?: string | null;
  hashcat_supported: boolean;
  john_input_kind: string;
  john_min_version?: string | null;
}
